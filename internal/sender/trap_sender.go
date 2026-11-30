package sender

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gosnmp/gosnmp"

	"snmp-trap-sim/internal/schema"
)

const (
	// SysUpTimeOID 為 RFC 3416 規定的 SNMPv2c Trap 首個固定變數（sysUpTime.0）。
	SysUpTimeOID = ".1.3.6.1.2.1.1.3.0"
	// SnmpTrapOID 為 RFC 3416 規定的 SNMPv2c Trap 第二個固定變數（snmpTrapOID.0）。
	SnmpTrapOID = ".1.3.6.1.6.3.1.1.4.1.0"
)

// SendOptions 控制單次或併發壓測發送的執行參數。
type SendOptions struct {
	Count       int
	Concurrency int
	Interval    time.Duration
	Timeout     time.Duration
}

// SendReport 記錄批次或壓測發送的結果統計。
type SendReport struct {
	Total    int
	Success  int
	Failed   int
	Duration time.Duration
	Errors   []error
}

// SuiteItemReport 記錄多劇本套件中單一項目的執行結果統計。
type SuiteItemReport struct {
	Index    int
	Label    string
	TrapOID  string
	OK       bool
	Total    int
	Success  int
	Failed   int
	Duration time.Duration
	Errors   []error
}

// SuiteReport 記錄整個多劇本套件的執行總覽與各項目明細。
type SuiteReport struct {
	Mode        string
	TotalItems  int
	TotalSent   int
	TotalFailed int
	Duration    time.Duration
	Results     []SuiteItemReport
}

// SendSuite 依據套件模式（parallel 或 sequential）執行所有已啟用的 Trap 劇本項目。
func SendSuite(ctx context.Context, suite *schema.TrapSuite) (*SuiteReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := suite.Validate(); err != nil {
		return nil, err
	}

	type indexedItem struct {
		origIndex int
		item      schema.SuiteItem
	}

	enabled := make([]indexedItem, 0, len(suite.Items))
	for idx, item := range suite.Items {
		if item.IsEnabled() {
			enabled = append(enabled, indexedItem{
				origIndex: idx,
				item:      item,
			})
		}
	}

	start := time.Now()
	results := make([]SuiteItemReport, len(enabled))

	if suite.Mode == "sequential" {
		for pos, entry := range enabled {
			results[pos] = executeSuiteItem(ctx, entry.origIndex, entry.item)
		}
	} else {
		var wg sync.WaitGroup
		for pos, entry := range enabled {
			wg.Add(1)
			go func(resultPos int, origIdx int, it schema.SuiteItem) {
				defer wg.Done()
				results[resultPos] = executeSuiteItem(ctx, origIdx, it)
			}(pos, entry.origIndex, entry.item)
		}
		wg.Wait()
	}

	totalSent := 0
	totalFailed := 0
	for _, r := range results {
		totalSent += r.Success
		totalFailed += r.Failed
	}

	return &SuiteReport{
		Mode:        suite.Mode,
		TotalItems:  len(enabled),
		TotalSent:   totalSent,
		TotalFailed: totalFailed,
		Duration:    time.Since(start),
		Results:     results,
	}, nil
}

func executeSuiteItem(ctx context.Context, origIdx int, item schema.SuiteItem) SuiteItemReport {
	itemStart := time.Now()
	trapOID := item.Payload.TrapOID
	if trapOID == "" && item.Payload.Version == "v1" {
		trapOID = item.Payload.Enterprise
	}
	label := strings.TrimSpace(item.Label)
	if label == "" {
		label = trapOID
	}

	count := item.Count
	if count <= 0 {
		count = 1
	}

	if item.DelayMs > 0 {
		timer := time.NewTimer(time.Duration(item.DelayMs) * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return SuiteItemReport{
				Index:    origIdx,
				Label:    label,
				TrapOID:  trapOID,
				OK:       false,
				Total:    count,
				Success:  0,
				Failed:   count,
				Duration: time.Since(itemStart),
				Errors:   []error{ctx.Err()},
			}
		case <-timer.C:
		}
	}

	payloadCopy := item.Payload
	batchReport, err := SendBatch(ctx, &payloadCopy, SendOptions{
		Count:       count,
		Concurrency: item.Concurrency,
		Interval:    time.Duration(item.IntervalMs) * time.Millisecond,
	})
	if err != nil {
		return SuiteItemReport{
			Index:    origIdx,
			Label:    label,
			TrapOID:  trapOID,
			OK:       false,
			Total:    count,
			Success:  0,
			Failed:   count,
			Duration: time.Since(itemStart),
			Errors:   []error{err},
		}
	}

	return SuiteItemReport{
		Index:    origIdx,
		Label:    label,
		TrapOID:  trapOID,
		OK:       batchReport.Failed == 0,
		Total:    batchReport.Total,
		Success:  batchReport.Success,
		Failed:   batchReport.Failed,
		Duration: time.Since(itemStart),
		Errors:   batchReport.Errors,
	}
}

// SendTrap 依據劇本內容組裝並發送單筆 SNMP Trap。
func SendTrap(payload *schema.TrapPayload) error {
	report, err := SendBatch(context.Background(), payload, SendOptions{
		Count:       1,
		Concurrency: 1,
	})
	if err != nil {
		return err
	}
	if report.Failed > 0 && len(report.Errors) > 0 {
		return report.Errors[0]
	}
	return nil
}

// SendBatch 使用 Goroutine Worker Pool 執行單次或高併發 SNMP Trap 發送。
func SendBatch(ctx context.Context, payload *schema.TrapPayload, opts SendOptions) (*SendReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := payload.Validate(); err != nil {
		return nil, err
	}

	trap, err := BuildSnmpTrap(payload)
	if err != nil {
		return nil, err
	}

	count := opts.Count
	if count <= 0 {
		count = 1
	}
	concurrency := opts.Concurrency
	if concurrency <= 0 {
		concurrency = 1
	}
	if concurrency > count {
		concurrency = count
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	start := time.Now()
	jobs := make(chan int, count)
	for i := 0; i < count; i++ {
		jobs <- i
	}
	close(jobs)

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		successes atomic.Int64
		failures  atomic.Int64
		errs      []error
	)

	const maxRecordedErrors = 20

	for worker := 0; worker < concurrency; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			client, err := newSNMPClient(payload, timeout)
			if err != nil {
				mu.Lock()
				if len(errs) < maxRecordedErrors {
					errs = append(errs, err)
				}
				mu.Unlock()
				return
			}
			if err := client.Connect(); err != nil {
				mu.Lock()
				if len(errs) < maxRecordedErrors {
					errs = append(errs, wrapConnectError(payload.LocalBindIP, err))
				}
				mu.Unlock()
				return
			}
			defer func() {
				if client.Conn != nil {
					if closeErr := client.Conn.Close(); closeErr != nil {
						mu.Lock()
						if len(errs) < maxRecordedErrors {
							errs = append(errs, fmt.Errorf("關閉 UDP 連線失敗：%w", closeErr))
						}
						mu.Unlock()
					}
				}
			}()

			for range jobs {
				if ctx.Err() != nil {
					failures.Add(1)
					mu.Lock()
					if len(errs) < maxRecordedErrors {
						errs = append(errs, ctx.Err())
					}
					mu.Unlock()
					continue
				}

				if _, sendErr := client.SendTrap(trap); sendErr != nil {
					failures.Add(1)
					mu.Lock()
					if len(errs) < maxRecordedErrors {
						errs = append(errs, fmt.Errorf("發送 Trap 封包失敗：%w", sendErr))
					}
					mu.Unlock()
				} else {
					successes.Add(1)
				}

				if opts.Interval > 0 {
					timer := time.NewTimer(opts.Interval)
					select {
					case <-ctx.Done():
						timer.Stop()
					case <-timer.C:
					}
				}
			}
		}()
	}

	wg.Wait()

	// 若所有 Worker 因連線失敗提前結束，將佇列中尚未處理的工作計入失敗次數
	remaining := len(jobs)
	if remaining > 0 {
		failures.Add(int64(remaining))
	}

	return &SendReport{
		Total:    count,
		Success:  int(successes.Load()),
		Failed:   int(failures.Load()),
		Duration: time.Since(start),
		Errors:   errs,
	}, nil
}

// BuildSnmpTrap 依據規範將 TrapPayload 轉換為 gosnmp.SnmpTrap，並嚴格確保 RFC 3416 變數順序。
func BuildSnmpTrap(payload *schema.TrapPayload) (gosnmp.SnmpTrap, error) {
	if err := payload.Validate(); err != nil {
		return gosnmp.SnmpTrap{}, err
	}

	customPDUs := make([]gosnmp.SnmpPDU, 0, len(payload.VarBinds))
	for idx, vb := range payload.VarBinds {
		pdu, err := convertVarBind(idx, vb)
		if err != nil {
			return gosnmp.SnmpTrap{}, err
		}
		customPDUs = append(customPDUs, pdu)
	}

	if payload.Version == "v1" {
		return gosnmp.SnmpTrap{
			Variables:    customPDUs,
			Enterprise:   payload.Enterprise,
			AgentAddress: payload.AgentAddr,
			GenericTrap:  payload.GenericTrap,
			SpecificTrap: payload.SpecificTrap,
			Timestamp:    uint(payload.SysUptime),
		}, nil
	}

	// RFC 3416 規範順序：
	// 1. sysUpTime.0 (.1.3.6.1.2.1.1.3.0) -> TimeTicks
	// 2. snmpTrapOID.0 (.1.3.6.1.6.3.1.1.4.1.0) -> ObjectIdentifier
	// 3. 依序附加自訂 varbinds
	vars := make([]gosnmp.SnmpPDU, 0, 2+len(customPDUs))
	vars = append(vars,
		gosnmp.SnmpPDU{
			Name:  SysUpTimeOID,
			Type:  gosnmp.TimeTicks,
			Value: payload.SysUptime,
		},
		gosnmp.SnmpPDU{
			Name:  SnmpTrapOID,
			Type:  gosnmp.ObjectIdentifier,
			Value: payload.TrapOID,
		},
	)
	vars = append(vars, customPDUs...)

	return gosnmp.SnmpTrap{
		Variables: vars,
	}, nil
}

func newSNMPClient(payload *schema.TrapPayload, timeout time.Duration) (*gosnmp.GoSNMP, error) {
	var ver gosnmp.SnmpVersion
	switch payload.Version {
	case "v2c":
		ver = gosnmp.Version2c
	case "v1":
		ver = gosnmp.Version1
	default:
		return nil, fmt.Errorf("不支援的 SNMP 版本：%s", payload.Version)
	}

	var localAddr string
	if payload.LocalBindIP != "" {
		localAddr = net.JoinHostPort(payload.LocalBindIP, "0")
	}

	return &gosnmp.GoSNMP{
		Target:    payload.TargetNMS,
		Port:      payload.TargetPort,
		LocalAddr: localAddr,
		Community: payload.Community,
		Version:   ver,
		Timeout:   timeout,
		Retries:   0,
	}, nil
}

func wrapConnectError(localBindIP string, err error) error {
	if localBindIP != "" {
		return fmt.Errorf("建立 UDP 連線或綁定來源 IP（%s）失敗，請確認本機網卡已設定該 IP 或 IP Alias：%w", localBindIP, err)
	}
	return fmt.Errorf("建立 UDP 連線失敗：%w", err)
}

func convertVarBind(idx int, vb schema.VarBind) (gosnmp.SnmpPDU, error) {
	typeName := strings.TrimSpace(vb.Type)
	switch typeName {
	case "Integer":
		val, err := toInt32(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.Integer,
			Value: int(val),
		}, nil

	case "OctetString":
		val, err := toOctetString(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.OctetString,
			Value: val,
		}, nil

	case "ObjectIdentifier":
		val, err := toStringValue(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		val = strings.TrimSpace(val)
		if err := schema.ValidateOID(val); err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, fmt.Errorf("ObjectIdentifier 值無效：%w", err))
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.ObjectIdentifier,
			Value: val,
		}, nil

	case "IPAddress":
		val, err := toIPv4String(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.IPAddress,
			Value: val,
		}, nil

	case "Counter32":
		val, err := toUint32(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.Counter32,
			Value: val,
		}, nil

	case "Gauge32", "Unsigned32":
		val, err := toUint32(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.Gauge32,
			Value: val,
		}, nil

	case "TimeTicks":
		val, err := toUint32(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.TimeTicks,
			Value: val,
		}, nil

	case "Counter64":
		val, err := toUint64(vb.Value)
		if err != nil {
			return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, err)
		}
		return gosnmp.SnmpPDU{
			Name:  vb.OID,
			Type:  gosnmp.Counter64,
			Value: val,
		}, nil

	default:
		return gosnmp.SnmpPDU{}, formatVarBindErr(idx, vb, fmt.Errorf("不支援的資料型態 %q", vb.Type))
	}
}

func formatVarBindErr(idx int, vb schema.VarBind, err error) error {
	label := vb.Name
	if label == "" {
		label = vb.OID
	}
	return fmt.Errorf("varbinds[%d]（%s，型態 %s）轉換失敗：%w", idx, label, vb.Type, err)
}

func toInt32(v any) (int32, error) {
	if v == nil {
		return 0, errors.New("值不可為 nil")
	}
	switch n := v.(type) {
	case int:
		if n < math.MinInt32 || n > math.MaxInt32 {
			return 0, fmt.Errorf("整數超出 int32 範圍（%d）", n)
		}
		return int32(n), nil
	case int32:
		return n, nil
	case int64:
		if n < math.MinInt32 || n > math.MaxInt32 {
			return 0, fmt.Errorf("整數超出 int32 範圍（%d）", n)
		}
		return int32(n), nil
	case uint:
		if n > math.MaxInt32 {
			return 0, fmt.Errorf("整數超出 int32 上限（%d）", n)
		}
		return int32(n), nil
	case uint32:
		if n > math.MaxInt32 {
			return 0, fmt.Errorf("整數超出 int32 上限（%d）", n)
		}
		return int32(n), nil
	case uint64:
		if n > math.MaxInt32 {
			return 0, fmt.Errorf("整數超出 int32 上限（%d）", n)
		}
		return int32(n), nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, errors.New("數值不可為 NaN 或無限大")
		}
		if math.Trunc(n) != n {
			return 0, fmt.Errorf("Integer 必須為整數，不可包含小數（%v）", n)
		}
		if n < math.MinInt32 || n > math.MaxInt32 {
			return 0, fmt.Errorf("數值超出 int32 範圍（%v）", n)
		}
		return int32(n), nil
	case json.Number:
		raw := strings.TrimSpace(n.String())
		parsed, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("無法解析為 int32 整數（%q）：%w", raw, err)
		}
		return int32(parsed), nil
	case string:
		raw := strings.TrimSpace(n)
		parsed, err := strconv.ParseInt(raw, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("字串無法解析為 int32 整數（%q）：%w", raw, err)
		}
		return int32(parsed), nil
	default:
		return 0, fmt.Errorf("預期數值型別，實際收到 %T", v)
	}
}

func toUint32(v any) (uint32, error) {
	if v == nil {
		return 0, errors.New("值不可為 nil")
	}
	switch n := v.(type) {
	case uint32:
		return n, nil
	case uint:
		if n > math.MaxUint32 {
			return 0, fmt.Errorf("無號整數超出 uint32 上限（%d）", n)
		}
		return uint32(n), nil
	case uint64:
		if n > math.MaxUint32 {
			return 0, fmt.Errorf("無號整數超出 uint32 上限（%d）", n)
		}
		return uint32(n), nil
	case int:
		if n < 0 || n > math.MaxUint32 {
			return 0, fmt.Errorf("整數超出 uint32 範圍（%d）", n)
		}
		return uint32(n), nil
	case int32:
		if n < 0 {
			return 0, fmt.Errorf("無號整數不可為負數（%d）", n)
		}
		return uint32(n), nil
	case int64:
		if n < 0 || n > math.MaxUint32 {
			return 0, fmt.Errorf("整數超出 uint32 範圍（%d）", n)
		}
		return uint32(n), nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, errors.New("數值不可為 NaN 或無限大")
		}
		if math.Trunc(n) != n {
			return 0, fmt.Errorf("必須為整數，不可包含小數（%v）", n)
		}
		if n < 0 || n > math.MaxUint32 {
			return 0, fmt.Errorf("數值超出 uint32 範圍（0 ~ %d）：%v", uint32(math.MaxUint32), n)
		}
		return uint32(n), nil
	case json.Number:
		raw := strings.TrimSpace(n.String())
		parsed, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("無法解析為 uint32 無號整數（%q）：%w", raw, err)
		}
		return uint32(parsed), nil
	case string:
		raw := strings.TrimSpace(n)
		parsed, err := strconv.ParseUint(raw, 10, 32)
		if err != nil {
			return 0, fmt.Errorf("字串無法解析為 uint32 無號整數（%q）：%w", raw, err)
		}
		return uint32(parsed), nil
	default:
		return 0, fmt.Errorf("預期無號數值型別，實際收到 %T", v)
	}
}

func toUint64(v any) (uint64, error) {
	if v == nil {
		return 0, errors.New("值不可為 nil")
	}
	switch n := v.(type) {
	case uint64:
		return n, nil
	case uint32:
		return uint64(n), nil
	case uint:
		return uint64(n), nil
	case int:
		if n < 0 {
			return 0, fmt.Errorf("Counter64 不可為負數（%d）", n)
		}
		return uint64(n), nil
	case int32:
		if n < 0 {
			return 0, fmt.Errorf("Counter64 不可為負數（%d）", n)
		}
		return uint64(n), nil
	case int64:
		if n < 0 {
			return 0, fmt.Errorf("Counter64 不可為負數（%d）", n)
		}
		return uint64(n), nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return 0, errors.New("數值不可為 NaN 或無限大")
		}
		if math.Trunc(n) != n {
			return 0, fmt.Errorf("Counter64 必須為整數，不可包含小數（%v）", n)
		}
		if n < 0 || n >= 18446744073709551616.0 {
			return 0, fmt.Errorf("數值超出 uint64 範圍（%v）", n)
		}
		return uint64(n), nil
	case json.Number:
		raw := strings.TrimSpace(n.String())
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("無法解析為 uint64 無號整數（%q）：%w", raw, err)
		}
		return parsed, nil
	case string:
		raw := strings.TrimSpace(n)
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("字串無法解析為 uint64 無號整數（%q）：%w", raw, err)
		}
		return parsed, nil
	default:
		return 0, fmt.Errorf("預期 uint64 數值型別，實際收到 %T", v)
	}
}

func toOctetString(v any) (string, error) {
	if v == nil {
		return "", errors.New("OctetString 值不可為 nil")
	}
	switch s := v.(type) {
	case string:
		return s, nil
	case []byte:
		return string(s), nil
	default:
		return "", fmt.Errorf("OctetString 預期字串型別，實際收到 %T", v)
	}
}

func toStringValue(v any) (string, error) {
	if v == nil {
		return "", errors.New("字串值不可為 nil")
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("預期字串型別，實際收到 %T", v)
	}
	return s, nil
}

func toIPv4String(v any) (string, error) {
	raw, err := toStringValue(v)
	if err != nil {
		return "", err
	}
	trimmed := strings.TrimSpace(raw)
	ip := net.ParseIP(trimmed)
	if ip == nil {
		return "", fmt.Errorf("無效的 IP 位址：%q", raw)
	}
	ip4 := ip.To4()
	if ip4 == nil {
		return "", fmt.Errorf("IPAddress 僅支援 IPv4 位址，收到：%q", raw)
	}
	return ip4.String(), nil
}
