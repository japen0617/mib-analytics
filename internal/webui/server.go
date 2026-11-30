package webui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gosnmp/gosnmp"

	"snmp-trap-sim/internal/schema"
	"snmp-trap-sim/internal/sender"
)

const (
	maxRecordedTraps   = 100
	maxBodyBytes       = 2 << 20 // 2 MiB
	maxSuiteItems      = 200
	maxSuiteTotalTraps = 100000
	maxConcurrencyCap  = 500
)

// Server 提供內建本機 Web UI、Trap 即時發送 API 與本機監聽驗證面板後端。
type Server struct {
	viewerHTML []byte

	mu         sync.Mutex
	listener   *gosnmp.TrapListener
	listenAddr string
	running    bool
	traps      []ReceivedTrap
	nextSeq    int64
}

// SendRequest 為 POST /api/send 的請求格式。
type SendRequest struct {
	Payload     schema.TrapPayload `json:"payload"`
	Count       int                `json:"count"`
	Concurrency int                `json:"concurrency"`
	IntervalMs  int                `json:"interval_ms"`
}

// SendResponse 為 POST /api/send 的回應格式。
type SendResponse struct {
	OK         bool     `json:"ok"`
	Total      int      `json:"total"`
	Success    int      `json:"success"`
	Failed     int      `json:"failed"`
	DurationMs float64  `json:"duration_ms"`
	Throughput float64  `json:"throughput"`
	Errors     []string `json:"errors,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// SuiteItemResultResponse 為 POST /api/send-suite 回應中的單一項目執行結果。
type SuiteItemResultResponse struct {
	Index      int      `json:"index"`
	Label      string   `json:"label"`
	TrapOID    string   `json:"trap_oid"`
	OK         bool     `json:"ok"`
	Total      int      `json:"total"`
	Success    int      `json:"success"`
	Failed     int      `json:"failed"`
	DurationMs float64  `json:"duration_ms"`
	Errors     []string `json:"errors,omitempty"`
}

// SendSuiteResponse 為 POST /api/send-suite 的回應格式。
type SendSuiteResponse struct {
	OK          bool                      `json:"ok"`
	Mode        string                    `json:"mode"`
	TotalItems  int                       `json:"total_items"`
	TotalSent   int                       `json:"total_sent"`
	TotalFailed int                       `json:"total_failed"`
	DurationMs  float64                   `json:"duration_ms"`
	Results     []SuiteItemResultResponse `json:"results"`
	Error       string                    `json:"error,omitempty"`
}

// ListenerStartRequest 為 POST /api/listener/start 的請求格式。
type ListenerStartRequest struct {
	ListenAddr string `json:"listen_addr"`
}

// ListenerStatusResponse 為監聽器狀態與已收封包回應格式。
type ListenerStatusResponse struct {
	OK         bool           `json:"ok"`
	Running    bool           `json:"running"`
	ListenAddr string         `json:"listen_addr"`
	Traps      []ReceivedTrap `json:"traps"`
	Error      string         `json:"error,omitempty"`
}

// ReceivedTrap 代表本機監聽器解碼後的一筆 SNMP Trap 紀錄。
type ReceivedTrap struct {
	Seq        int64            `json:"seq"`
	ReceivedAt string           `json:"received_at"`
	Source     string           `json:"source"`
	Version    string           `json:"version"`
	Community  string           `json:"community"`
	TrapOID    string           `json:"trap_oid"`
	VarBinds   []DecodedVarBind `json:"varbinds"`
}

// DecodedVarBind 代表解碼後的單一變數綁定。
type DecodedVarBind struct {
	Index int    `json:"index"`
	OID   string `json:"oid"`
	Type  string `json:"type"`
	Value string `json:"value"`
}

// NewServer 建立 Web UI 伺服器實例。
func NewServer(viewerHTML []byte) *Server {
	return &Server{
		viewerHTML: viewerHTML,
		traps:      make([]ReceivedTrap, 0, maxRecordedTraps),
	}
}

// Handler 回傳註冊完成所有路由的 http.Handler。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/send", s.handleSend)
	mux.HandleFunc("/api/send-suite", s.handleSendSuite)
	mux.HandleFunc("/api/listener/start", s.handleListenerStart)
	mux.HandleFunc("/api/listener/stop", s.handleListenerStop)
	mux.HandleFunc("/api/listener/clear", s.handleListenerClear)
	mux.HandleFunc("/api/listener/status", s.handleListenerStatus)
	return mux
}

// Run 啟動本機 HTTP 服務並持續執行直到 ctx 取消或發生錯誤。
func (s *Server) Run(ctx context.Context, listenAddr string) error {
	httpSrv := &http.Server{
		Addr:              listenAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		} else {
			errCh <- nil
		}
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.Close()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("關閉 Web UI 伺服器失敗：%w", err)
		}
		return nil
	case err := <-errCh:
		s.Close()
		return err
	}
}

// Close 停止內部可能仍在運作的 TrapListener。
func (s *Server) Close() {
	s.stopListenerLocked()
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" && r.URL.Path != "/mib-oid-viewer.html" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "僅支援 GET 請求", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if _, err := w.Write(s.viewerHTML); err != nil {
		return
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"ok": false, "error": "僅支援 GET 請求"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"mode": "web",
	})
}

func (s *Server) handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, SendResponse{OK: false, Error: "僅支援 POST 請求"})
		return
	}

	defer func() {
		if closeErr := r.Body.Close(); closeErr != nil {
			return
		}
	}()

	var req SendRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, SendResponse{
			OK:    false,
			Error: fmt.Sprintf("解析請求 JSON 失敗：%v", err),
		})
		return
	}

	if err := req.Payload.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, SendResponse{
			OK:    false,
			Error: fmt.Sprintf("劇本驗證失敗：%v", err),
		})
		return
	}

	if req.Count <= 0 {
		req.Count = 1
	}
	if req.Count > 100000 {
		writeJSON(w, http.StatusBadRequest, SendResponse{
			OK:    false,
			Error: "單次網頁發送次數上限為 100000 筆",
		})
		return
	}
	if req.Concurrency <= 0 {
		req.Concurrency = 1
	}
	if req.Concurrency > 500 {
		writeJSON(w, http.StatusBadRequest, SendResponse{
			OK:    false,
			Error: "單次網頁併發執行緒上限為 500",
		})
		return
	}
	if req.IntervalMs < 0 {
		writeJSON(w, http.StatusBadRequest, SendResponse{
			OK:    false,
			Error: "發送間隔不可為負數",
		})
		return
	}

	report, err := sender.SendBatch(r.Context(), &req.Payload, sender.SendOptions{
		Count:       req.Count,
		Concurrency: req.Concurrency,
		Interval:    time.Duration(req.IntervalMs) * time.Millisecond,
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, SendResponse{
			OK:    false,
			Error: fmt.Sprintf("發送 Trap 失敗：%v", err),
		})
		return
	}

	errStrings := make([]string, 0, len(report.Errors))
	for _, e := range report.Errors {
		errStrings = append(errStrings, e.Error())
	}

	throughput := 0.0
	if report.Duration > 0 {
		throughput = float64(report.Success) / report.Duration.Seconds()
	}

	statusCode := http.StatusOK
	if report.Failed > 0 && report.Success == 0 {
		statusCode = http.StatusBadGateway
	}

	writeJSON(w, statusCode, SendResponse{
		OK:         report.Failed == 0,
		Total:      report.Total,
		Success:    report.Success,
		Failed:     report.Failed,
		DurationMs: float64(report.Duration.Microseconds()) / 1000.0,
		Throughput: throughput,
		Errors:     errStrings,
	})
}

func (s *Server) handleSendSuite(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, SendSuiteResponse{OK: false, Error: "僅支援 POST 請求"})
		return
	}

	defer func() {
		if closeErr := r.Body.Close(); closeErr != nil {
			return
		}
	}()

	var suite schema.TrapSuite
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	dec.UseNumber()
	if err := dec.Decode(&suite); err != nil {
		writeJSON(w, http.StatusBadRequest, SendSuiteResponse{
			OK:    false,
			Error: fmt.Sprintf("解析套件 JSON 失敗：%v", err),
		})
		return
	}

	if len(suite.Items) > maxSuiteItems {
		writeJSON(w, http.StatusBadRequest, SendSuiteResponse{
			OK:    false,
			Error: fmt.Sprintf("單次網頁多劇本項目上限為 %d 筆，收到 %d 筆", maxSuiteItems, len(suite.Items)),
		})
		return
	}

	if err := suite.Validate(); err != nil {
		writeJSON(w, http.StatusBadRequest, SendSuiteResponse{
			OK:    false,
			Error: fmt.Sprintf("套件驗證失敗：%v", err),
		})
		return
	}

	totalPlannedTraps := 0
	for idx, item := range suite.Items {
		if !item.IsEnabled() {
			continue
		}
		if item.Concurrency > maxConcurrencyCap {
			writeJSON(w, http.StatusBadRequest, SendSuiteResponse{
				OK:    false,
				Error: fmt.Sprintf("items[%d] 併發執行緒上限為 %d", idx, maxConcurrencyCap),
			})
			return
		}
		totalPlannedTraps += item.Count
		if totalPlannedTraps > maxSuiteTotalTraps {
			writeJSON(w, http.StatusBadRequest, SendSuiteResponse{
				OK:    false,
				Error: fmt.Sprintf("單次網頁多劇本發送總封包數上限為 %d 筆", maxSuiteTotalTraps),
			})
			return
		}
	}

	report, err := sender.SendSuite(r.Context(), &suite)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, SendSuiteResponse{
			OK:    false,
			Error: fmt.Sprintf("執行多劇本套件失敗：%v", err),
		})
		return
	}

	itemResults := make([]SuiteItemResultResponse, 0, len(report.Results))
	for _, res := range report.Results {
		errStrings := make([]string, 0, len(res.Errors))
		for _, e := range res.Errors {
			errStrings = append(errStrings, e.Error())
		}
		itemResults = append(itemResults, SuiteItemResultResponse{
			Index:      res.Index,
			Label:      res.Label,
			TrapOID:    res.TrapOID,
			OK:         res.OK,
			Total:      res.Total,
			Success:    res.Success,
			Failed:     res.Failed,
			DurationMs: float64(res.Duration.Microseconds()) / 1000.0,
			Errors:     errStrings,
		})
	}

	statusCode := http.StatusOK
	if report.TotalFailed > 0 && report.TotalSent == 0 {
		statusCode = http.StatusBadGateway
	}

	writeJSON(w, statusCode, SendSuiteResponse{
		OK:          report.TotalFailed == 0,
		Mode:        report.Mode,
		TotalItems:  report.TotalItems,
		TotalSent:   report.TotalSent,
		TotalFailed: report.TotalFailed,
		DurationMs:  float64(report.Duration.Microseconds()) / 1000.0,
		Results:     itemResults,
	})
}

func (s *Server) handleListenerStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ListenerStatusResponse{OK: false, Error: "僅支援 POST 請求"})
		return
	}
	defer func() {
		if closeErr := r.Body.Close(); closeErr != nil {
			return
		}
	}()

	var req ListenerStartRequest
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, ListenerStatusResponse{OK: false, Error: fmt.Sprintf("讀取請求失敗：%v", err)})
		return
	}
	if len(strings.TrimSpace(string(bodyBytes))) > 0 {
		if err := json.Unmarshal(bodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, ListenerStatusResponse{OK: false, Error: fmt.Sprintf("解析 JSON 失敗：%v", err)})
			return
		}
	}

	addr := strings.TrimSpace(req.ListenAddr)
	if addr == "" {
		addr = "127.0.0.1:1162"
	}
	if _, _, splitErr := net.SplitHostPort(addr); splitErr != nil {
		writeJSON(w, http.StatusBadRequest, ListenerStatusResponse{
			OK:    false,
			Error: fmt.Sprintf("監聽位址格式錯誤（應為 IP:Port，例如 127.0.0.1:1162）：%v", splitErr),
		})
		return
	}

	if err := s.startListener(addr); err != nil {
		writeJSON(w, http.StatusBadRequest, ListenerStatusResponse{
			OK:    false,
			Error: err.Error(),
		})
		return
	}

	writeJSON(w, http.StatusOK, s.snapshotStatus())
}

func (s *Server) handleListenerStop(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ListenerStatusResponse{OK: false, Error: "僅支援 POST 請求"})
		return
	}
	s.stopListenerLocked()
	writeJSON(w, http.StatusOK, s.snapshotStatus())
}

func (s *Server) handleListenerClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, ListenerStatusResponse{OK: false, Error: "僅支援 POST 請求"})
		return
	}
	s.mu.Lock()
	s.traps = s.traps[:0]
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.snapshotStatus())
}

func (s *Server) handleListenerStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, ListenerStatusResponse{OK: false, Error: "僅支援 GET 請求"})
		return
	}
	writeJSON(w, http.StatusOK, s.snapshotStatus())
}

func (s *Server) startListener(addr string) error {
	s.stopListenerLocked()

	tl := gosnmp.NewTrapListener()
	tl.Params = gosnmp.Default
	tl.OnNewTrap = func(packet *gosnmp.SnmpPacket, remote *net.UDPAddr) {
		s.recordTrap(packet, remote)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- tl.Listen(addr)
	}()

	select {
	case <-tl.Listening():
		s.mu.Lock()
		s.listener = tl
		s.listenAddr = addr
		s.running = true
		s.mu.Unlock()
		return nil
	case err := <-errCh:
		return fmt.Errorf("啟動本機 Trap 監聽器失敗（%s）：%w", addr, err)
	case <-time.After(3 * time.Second):
		tl.Close()
		return fmt.Errorf("啟動本機 Trap 監聽器逾時（%s）", addr)
	}
}

func (s *Server) stopListenerLocked() {
	s.mu.Lock()
	tl := s.listener
	s.listener = nil
	s.running = false
	s.mu.Unlock()

	if tl != nil {
		tl.Close()
	}
}

func (s *Server) recordTrap(packet *gosnmp.SnmpPacket, remote *net.UDPAddr) {
	var trapOID string
	varbinds := make([]DecodedVarBind, 0, len(packet.Variables))
	for idx, v := range packet.Variables {
		valStr := formatPDUValue(v)
		if v.Name == sender.SnmpTrapOID {
			trapOID = valStr
		}
		varbinds = append(varbinds, DecodedVarBind{
			Index: idx,
			OID:   v.Name,
			Type:  formatAsnType(v.Type),
			Value: valStr,
		})
	}

	source := ""
	if remote != nil {
		source = remote.String()
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextSeq++
	entry := ReceivedTrap{
		Seq:        s.nextSeq,
		ReceivedAt: time.Now().Format("15:04:05.000"),
		Source:     source,
		Version:    packet.Version.String(),
		Community:  packet.Community,
		TrapOID:    trapOID,
		VarBinds:   varbinds,
	}
	// 最新收到的封包排在最前面，便於網頁即時檢視
	s.traps = append([]ReceivedTrap{entry}, s.traps...)
	if len(s.traps) > maxRecordedTraps {
		s.traps = s.traps[:maxRecordedTraps]
	}
}

func (s *Server) snapshotStatus() ListenerStatusResponse {
	s.mu.Lock()
	defer s.mu.Unlock()

	copied := make([]ReceivedTrap, len(s.traps))
	copy(copied, s.traps)

	return ListenerStatusResponse{
		OK:         true,
		Running:    s.running,
		ListenAddr: s.listenAddr,
		Traps:      copied,
	}
}

func writeJSON(w http.ResponseWriter, statusCode int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(statusCode)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		return
	}
}

func formatAsnType(t gosnmp.Asn1BER) string {
	switch t {
	case gosnmp.Integer:
		return "Integer"
	case gosnmp.OctetString:
		return "OctetString"
	case gosnmp.ObjectIdentifier:
		return "ObjectIdentifier"
	case gosnmp.IPAddress:
		return "IPAddress"
	case gosnmp.Counter32:
		return "Counter32"
	case gosnmp.Gauge32:
		return "Gauge32"
	case gosnmp.TimeTicks:
		return "TimeTicks"
	case gosnmp.Counter64:
		return "Counter64"
	default:
		return fmt.Sprintf("0x%02x", byte(t))
	}
}

func formatPDUValue(pdu gosnmp.SnmpPDU) string {
	switch v := pdu.Value.(type) {
	case []byte:
		return string(v)
	default:
		return fmt.Sprintf("%v", v)
	}
}
