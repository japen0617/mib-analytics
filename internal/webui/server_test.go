package webui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func pickFreeUDPPort(t *testing.T) uint16 {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("無法取得可用 UDP 埠：%v", err)
	}
	port := uint16(conn.LocalAddr().(*net.UDPAddr).Port)
	if closeErr := conn.Close(); closeErr != nil {
		t.Fatalf("關閉探測埠失敗：%v", closeErr)
	}
	return port
}

func TestWebUI_SendAndListen_GEPortLinkUpAndLinkDown(t *testing.T) {
	srv := NewServer([]byte("<html><body>ok</body></html>"))
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. 驗證 /api/health
	healthResp, err := http.Get(ts.URL + "/api/health")
	if err != nil {
		t.Fatalf("呼叫 /api/health 失敗：%v", err)
	}
	if healthResp.StatusCode != http.StatusOK {
		t.Fatalf("/api/health 預期 200，實際 %d", healthResp.StatusCode)
	}
	if closeErr := healthResp.Body.Close(); closeErr != nil {
		t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
	}

	// 2. 啟動內建本機監聽器
	udpPort := pickFreeUDPPort(t)
	listenAddr := fmt.Sprintf("127.0.0.1:%d", udpPort)
	startBody := fmt.Sprintf(`{"listen_addr": %q}`, listenAddr)
	startResp, err := http.Post(ts.URL+"/api/listener/start", "application/json", bytes.NewBufferString(startBody))
	if err != nil {
		t.Fatalf("呼叫 /api/listener/start 失敗：%v", err)
	}
	if startResp.StatusCode != http.StatusOK {
		t.Fatalf("/api/listener/start 預期 200，實際 %d", startResp.StatusCode)
	}
	if closeErr := startResp.Body.Close(); closeErr != nil {
		t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
	}

	// 3. 依序透過 /api/send 發送 .1.3.6.1.4.1.5833.2017.8.1.2.1 (LinkUp) 與 .1.3.6.1.4.1.5833.2017.8.1.2.2 (LinkDown)
	targetTraps := []struct {
		name    string
		oid     string
		seqID   int
		ifIndex int
	}{
		{
			name:    "iswTrapEvtGEPortLinkup",
			oid:     ".1.3.6.1.4.1.5833.2017.8.1.2.1",
			seqID:   201,
			ifIndex: 1,
		},
		{
			name:    "iswTrapEvtGEPortLinkdown",
			oid:     ".1.3.6.1.4.1.5833.2017.8.1.2.2",
			seqID:   202,
			ifIndex: 2,
		},
	}

	for _, tc := range targetTraps {
		reqBody := fmt.Sprintf(`{
			"payload": {
				"target_nms": "127.0.0.1",
				"target_port": %d,
				"local_bind_ip": "",
				"community": "public",
				"version": "v2c",
				"sys_uptime": 123456,
				"trap_oid": %q,
				"varbinds": [
					{"name": "iswEventSeqId", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.2", "type": "Gauge32", "value": %d},
					{"name": "iswEventIfIndex", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.4", "type": "Integer", "value": %d},
					{"name": "iswEventTime", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.6", "type": "OctetString", "value": "2026-11-30 16:30:00"}
				]
			},
			"count": 1,
			"concurrency": 1,
			"interval_ms": 0
		}`, udpPort, tc.oid, tc.seqID, tc.ifIndex)

		resp, sendErr := http.Post(ts.URL+"/api/send", "application/json", bytes.NewBufferString(reqBody))
		if sendErr != nil {
			t.Fatalf("發送 %s 失敗：%v", tc.name, sendErr)
		}
		var parsed SendResponse
		if decErr := json.NewDecoder(resp.Body).Decode(&parsed); decErr != nil {
			t.Fatalf("解碼 /api/send 回應失敗：%v", decErr)
		}
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
		}
		if resp.StatusCode != http.StatusOK || !parsed.OK || parsed.Success != 1 || parsed.Failed != 0 {
			t.Fatalf("發送 %s 回應異常：status=%d body=%+v", tc.name, resp.StatusCode, parsed)
		}
	}

	// 4. 查詢 /api/listener/status，驗證兩筆 Trap OID 皆完整收到與解碼
	deadline := time.Now().Add(3 * time.Second)
	var status ListenerStatusResponse
	for time.Now().Before(deadline) {
		stResp, stErr := http.Get(ts.URL + "/api/listener/status")
		if stErr != nil {
			t.Fatalf("查詢 /api/listener/status 失敗：%v", stErr)
		}
		if decErr := json.NewDecoder(stResp.Body).Decode(&status); decErr != nil {
			t.Fatalf("解碼監聽狀態失敗：%v", decErr)
		}
		if closeErr := stResp.Body.Close(); closeErr != nil {
			t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
		}
		if len(status.Traps) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if len(status.Traps) != 2 {
		t.Fatalf("預期監聽器收到 2 筆 Trap，實際收到 %d 筆", len(status.Traps))
	}

	seenOIDs := make(map[string]bool)
	for _, tr := range status.Traps {
		seenOIDs[tr.TrapOID] = true
		if len(tr.VarBinds) != 5 {
			t.Errorf("Trap %s 預期包含 5 個 VarBind（2 個 RFC 3416 固定 + 3 個自訂），實際 %d", tr.TrapOID, len(tr.VarBinds))
		}
	}

	if !seenOIDs[".1.3.6.1.4.1.5833.2017.8.1.2.1"] {
		t.Errorf("未收到 .1.3.6.1.4.1.5833.2017.8.1.2.1（iswTrapEvtGEPortLinkup）")
	}
	if !seenOIDs[".1.3.6.1.4.1.5833.2017.8.1.2.2"] {
		t.Errorf("未收到 .1.3.6.1.4.1.5833.2017.8.1.2.2（iswTrapEvtGEPortLinkdown）")
	}
}

func TestWebUI_SendSuite_ParallelAndSequential(t *testing.T) {
	srv := NewServer([]byte("<html><body>ok</body></html>"))
	defer srv.Close()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	udpPort := pickFreeUDPPort(t)
	listenAddr := fmt.Sprintf("127.0.0.1:%d", udpPort)
	startBody := fmt.Sprintf(`{"listen_addr": %q}`, listenAddr)
	startResp, err := http.Post(ts.URL+"/api/listener/start", "application/json", bytes.NewBufferString(startBody))
	if err != nil {
		t.Fatalf("呼叫 /api/listener/start 失敗：%v", err)
	}
	if startResp.StatusCode != http.StatusOK {
		t.Fatalf("/api/listener/start 預期 200，實際 %d", startResp.StatusCode)
	}
	if closeErr := startResp.Body.Close(); closeErr != nil {
		t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
	}

	const (
		linkUpOID   = ".1.3.6.1.4.1.5833.2017.8.1.2.1"
		linkDownOID = ".1.3.6.1.4.1.5833.2017.8.1.2.2"
	)

	modes := []struct {
		mode          string
		secondDelayMs int
		expectedTotal int
	}{
		{mode: "parallel", secondDelayMs: 0, expectedTotal: 2},
		{mode: "sequential", secondDelayMs: 60, expectedTotal: 4},
	}

	for _, tc := range modes {
		reqBody := fmt.Sprintf(`{
			"name": "GE 埠雙 Trap 測試（%s）",
			"mode": %q,
			"defaults": {
				"target_nms": "127.0.0.1",
				"target_port": %d,
				"community": "public",
				"version": "v2c"
			},
			"items": [
				{
					"label": "iswTrapEvtGEPortLinkdown",
					"enabled": true,
					"count": 1,
					"concurrency": 1,
					"interval_ms": 0,
					"delay_ms": 0,
					"payload": {
						"sys_uptime": 123456,
						"trap_oid": %q,
						"varbinds": [
							{"name": "iswEventSeqId", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.2", "type": "Gauge32", "value": 401},
							{"name": "iswEventIfIndex", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.4", "type": "Integer", "value": 1},
							{"name": "iswEventTime", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.6", "type": "OctetString", "value": "2026-11-30 16:50:00"}
						]
					}
				},
				{
					"label": "iswTrapEvtGEPortLinkup",
					"enabled": true,
					"count": 1,
					"concurrency": 1,
					"interval_ms": 0,
					"delay_ms": %d,
					"payload": {
						"sys_uptime": 123500,
						"trap_oid": %q,
						"varbinds": [
							{"name": "iswEventSeqId", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.2", "type": "Gauge32", "value": 402},
							{"name": "iswEventIfIndex", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.4", "type": "Integer", "value": 1},
							{"name": "iswEventTime", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.6", "type": "OctetString", "value": "2026-11-30 16:50:01"}
						]
					}
				}
			]
		}`, tc.mode, tc.mode, udpPort, linkDownOID, tc.secondDelayMs, linkUpOID)

		resp, postErr := http.Post(ts.URL+"/api/send-suite", "application/json", bytes.NewBufferString(reqBody))
		if postErr != nil {
			t.Fatalf("呼叫 /api/send-suite（%s）失敗：%v", tc.mode, postErr)
		}
		var parsed SendSuiteResponse
		if decErr := json.NewDecoder(resp.Body).Decode(&parsed); decErr != nil {
			t.Fatalf("解碼 /api/send-suite 回應失敗：%v", decErr)
		}
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
		}

		if resp.StatusCode != http.StatusOK || !parsed.OK || parsed.Mode != tc.mode || parsed.TotalItems != 2 || parsed.TotalSent != 2 || parsed.TotalFailed != 0 {
			t.Fatalf("/api/send-suite（%s）回應異常：status=%d body=%+v", tc.mode, resp.StatusCode, parsed)
		}
		if len(parsed.Results) != 2 || parsed.Results[0].Index != 0 || parsed.Results[1].Index != 1 {
			t.Fatalf("/api/send-suite（%s）結果明細異常：%+v", tc.mode, parsed.Results)
		}

		deadline := time.Now().Add(3 * time.Second)
		var status ListenerStatusResponse
		for time.Now().Before(deadline) {
			stResp, stErr := http.Get(ts.URL + "/api/listener/status")
			if stErr != nil {
				t.Fatalf("查詢 /api/listener/status 失敗：%v", stErr)
			}
			if decErr := json.NewDecoder(stResp.Body).Decode(&status); decErr != nil {
				t.Fatalf("解碼監聽狀態失敗：%v", decErr)
			}
			if closeErr := stResp.Body.Close(); closeErr != nil {
				t.Fatalf("關閉回應 Body 失敗：%v", closeErr)
			}
			if len(status.Traps) >= tc.expectedTotal {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if len(status.Traps) != tc.expectedTotal {
			t.Fatalf("%s 模式預期累計收到 %d 筆 Trap，實際收到 %d 筆", tc.mode, tc.expectedTotal, len(status.Traps))
		}
	}
}
