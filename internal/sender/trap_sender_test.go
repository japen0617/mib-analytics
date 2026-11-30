package sender

import (
	"context"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"

	"snmp-trap-sim/internal/schema"
)

func TestBuildSnmpTrap_AllTypesAndRFC3416Order(t *testing.T) {
	jsonInput := `{
		"target_nms": "127.0.0.1",
		"target_port": 1162,
		"local_bind_ip": "",
		"community": "public",
		"version": "v2c",
		"sys_uptime": 987654,
		"trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.2",
		"varbinds": [
			{"name": "vInt", "oid": ".1.3.6.1.4.1.5833.1.1", "type": "Integer", "value": -42},
			{"name": "vStr", "oid": ".1.3.6.1.4.1.5833.1.2", "type": "OctetString", "value": "HF528-Port-1"},
			{"name": "vOid", "oid": ".1.3.6.1.4.1.5833.1.3", "type": "ObjectIdentifier", "value": ".1.3.6.1.4.1.5833.2017"},
			{"name": "vIp", "oid": ".1.3.6.1.4.1.5833.1.4", "type": "IPAddress", "value": "10.20.30.101"},
			{"name": "vC32", "oid": ".1.3.6.1.4.1.5833.1.5", "type": "Counter32", "value": 4294967295},
			{"name": "vG32", "oid": ".1.3.6.1.4.1.5833.1.6", "type": "Gauge32", "value": 1005},
			{"name": "vTick", "oid": ".1.3.6.1.4.1.5833.1.7", "type": "TimeTicks", "value": 12345},
			{"name": "vC64", "oid": ".1.3.6.1.4.1.5833.1.8", "type": "Counter64", "value": 18446744073709551615}
		]
	}`

	payload, err := schema.ParseTrapPayload([]byte(jsonInput))
	if err != nil {
		t.Fatalf("解析測試劇本失敗：%v", err)
	}

	trap, err := BuildSnmpTrap(payload)
	if err != nil {
		t.Fatalf("BuildSnmpTrap 失敗：%v", err)
	}

	if len(trap.Variables) != 10 {
		t.Fatalf("預期 10 個 PDU（2 個固定 + 8 個自訂），實際取得 %d", len(trap.Variables))
	}

	// 驗證 RFC 3416 前兩個固定變數
	if trap.Variables[0].Name != SysUpTimeOID || trap.Variables[0].Type != gosnmp.TimeTicks || trap.Variables[0].Value != uint32(987654) {
		t.Fatalf("第 1 個變數應為 sysUpTime.0，實際：%#v", trap.Variables[0])
	}
	if trap.Variables[1].Name != SnmpTrapOID || trap.Variables[1].Type != gosnmp.ObjectIdentifier || trap.Variables[1].Value != ".1.3.6.1.4.1.5833.2017.8.1.2.2" {
		t.Fatalf("第 2 個變數應為 snmpTrapOID.0，實際：%#v", trap.Variables[1])
	}

	// 驗證 8 種資料型態轉換結果
	if trap.Variables[2].Type != gosnmp.Integer || trap.Variables[2].Value != -42 {
		t.Errorf("Integer 轉換異常：%#v", trap.Variables[2])
	}
	if trap.Variables[3].Type != gosnmp.OctetString || trap.Variables[3].Value != "HF528-Port-1" {
		t.Errorf("OctetString 轉換異常：%#v", trap.Variables[3])
	}
	if trap.Variables[4].Type != gosnmp.ObjectIdentifier || trap.Variables[4].Value != ".1.3.6.1.4.1.5833.2017" {
		t.Errorf("ObjectIdentifier 轉換異常：%#v", trap.Variables[4])
	}
	if trap.Variables[5].Type != gosnmp.IPAddress || trap.Variables[5].Value != "10.20.30.101" {
		t.Errorf("IPAddress 轉換異常：%#v", trap.Variables[5])
	}
	if trap.Variables[6].Type != gosnmp.Counter32 || trap.Variables[6].Value != uint32(4294967295) {
		t.Errorf("Counter32 轉換異常：%#v", trap.Variables[6])
	}
	if trap.Variables[7].Type != gosnmp.Gauge32 || trap.Variables[7].Value != uint32(1005) {
		t.Errorf("Gauge32 轉換異常：%#v", trap.Variables[7])
	}
	if trap.Variables[8].Type != gosnmp.TimeTicks || trap.Variables[8].Value != uint32(12345) {
		t.Errorf("TimeTicks 轉換異常：%#v", trap.Variables[8])
	}
	if trap.Variables[9].Type != gosnmp.Counter64 || trap.Variables[9].Value != uint64(18446744073709551615) {
		t.Errorf("Counter64 轉換異常：%#v", trap.Variables[9])
	}
}

func TestBuildSnmpTrap_ValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		vb   schema.VarBind
	}{
		{
			name: "Integer 包含小數（float64）",
			vb:   schema.VarBind{Name: "p", OID: ".1.3.6.1.4.1.5833.1", Type: "Integer", Value: 12.5},
		},
		{
			name: "Counter32 為負數",
			vb:   schema.VarBind{Name: "p", OID: ".1.3.6.1.4.1.5833.1", Type: "Counter32", Value: float64(-1)},
		},
		{
			name: "Gauge32 超出 uint32 上限",
			vb:   schema.VarBind{Name: "p", OID: ".1.3.6.1.4.1.5833.1", Type: "Gauge32", Value: float64(4294967296)},
		},
		{
			name: "IPAddress 給入 IPv6",
			vb:   schema.VarBind{Name: "p", OID: ".1.3.6.1.4.1.5833.1", Type: "IPAddress", Value: "::1"},
		},
		{
			name: "ObjectIdentifier 格式錯誤",
			vb:   schema.VarBind{Name: "p", OID: ".1.3.6.1.4.1.5833.1", Type: "ObjectIdentifier", Value: "not.an.oid"},
		},
		{
			name: "不支援的型態",
			vb:   schema.VarBind{Name: "p", OID: ".1.3.6.1.4.1.5833.1", Type: "UnknownType", Value: 1},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := &schema.TrapPayload{
				TargetNMS:  "127.0.0.1",
				TargetPort: 162,
				Community:  "public",
				Version:    "v2c",
				TrapOID:    ".1.3.6.1.4.1.5833.2017.8.1.2.2",
				VarBinds:   []schema.VarBind{tc.vb},
			}
			if _, err := BuildSnmpTrap(p); err == nil {
				t.Fatalf("案例 %q 預期應回傳錯誤，但卻成功了", tc.name)
			}
		})
	}
}

func startLocalTrapListener(t *testing.T) (uint16, <-chan *gosnmp.SnmpPacket, func()) {
	t.Helper()

	// 先透過 UDP 取得一個可用隨機埠
	probe, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("無法取得可用 UDP 埠：%v", err)
	}
	port := uint16(probe.LocalAddr().(*net.UDPAddr).Port)
	if closeErr := probe.Close(); closeErr != nil {
		t.Fatalf("關閉探測埠失敗：%v", closeErr)
	}

	received := make(chan *gosnmp.SnmpPacket, 64)
	tl := gosnmp.NewTrapListener()
	tl.Params = gosnmp.Default
	tl.OnNewTrap = func(packet *gosnmp.SnmpPacket, addr *net.UDPAddr) {
		received <- packet
	}

	listenAddr := fmt.Sprintf("127.0.0.1:%d", port)
	errCh := make(chan error, 1)
	go func() {
		errCh <- tl.Listen(listenAddr)
	}()

	select {
	case <-tl.Listening():
	case listenErr := <-errCh:
		t.Fatalf("啟動本機 TrapListener 失敗：%v", listenErr)
	case <-time.After(3 * time.Second):
		t.Fatal("等待 TrapListener 就緒逾時")
	}

	cleanup := func() {
		tl.Close()
	}
	return port, received, cleanup
}

func TestLoopbackTrapSendAndReceive_IMPHF528(t *testing.T) {
	port, received, cleanup := startLocalTrapListener(t)
	defer cleanup()

	// 依 IMP_HF528_v1.3_Y2021.mib 中 iswTrapEvtSysUserLoginSuccess 定義構造真實劇本
	jsonScript := fmt.Sprintf(`{
		"target_nms": "127.0.0.1",
		"target_port": %d,
		"local_bind_ip": "127.0.0.1",
		"community": "public",
		"version": "v2c",
		"sys_uptime": 360000,
		"trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.1.18",
		"varbinds": [
			{"name": "iswEventSeqId", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.2", "type": "Gauge32", "value": 101},
			{"name": "iswEventEntPhyIndex", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.3", "type": "Integer", "value": 1},
			{"name": "iswEventTime", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.6", "type": "OctetString", "value": "2026-11-30 16:00:00"},
			{"name": "iswEventUserLoginIp", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.7", "type": "IPAddress", "value": "192.168.10.88"},
			{"name": "iswEventUserLoginMethod", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.8", "type": "Integer", "value": 3},
			{"name": "iswEventUserLoginName", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.9", "type": "OctetString", "value": "admin"}
		]
	}`, port)

	payload, err := schema.ParseTrapPayload([]byte(jsonScript))
	if err != nil {
		t.Fatalf("解析 IMP_HF528 劇本失敗：%v", err)
	}

	if err := SendTrap(payload); err != nil {
		t.Fatalf("發送 IMP_HF528 Trap 失敗：%v", err)
	}

	var pkt *gosnmp.SnmpPacket
	select {
	case pkt = <-received:
	case <-time.After(3 * time.Second):
		t.Fatal("未於期限內收到本機發送的 SNMPv2c Trap 封包")
	}

	if pkt.Version != gosnmp.Version2c {
		t.Errorf("預期 SNMPv2c，實際：%v", pkt.Version)
	}
	if pkt.Community != "public" {
		t.Errorf("預期 community 為 public，實際：%q", pkt.Community)
	}
	if len(pkt.Variables) != 8 {
		t.Fatalf("預期收到 8 個 VarBind（2 個固定 + 6 個自訂），實際：%d", len(pkt.Variables))
	}
	if pkt.Variables[0].Name != SysUpTimeOID || pkt.Variables[0].Type != gosnmp.TimeTicks {
		t.Errorf("第 1 個接收變數非 sysUpTime.0：%#v", pkt.Variables[0])
	}
	if pkt.Variables[1].Name != SnmpTrapOID || pkt.Variables[1].Value != ".1.3.6.1.4.1.5833.2017.8.1.1.18" {
		t.Errorf("第 2 個接收變數非預期 snmpTrapOID.0：%#v", pkt.Variables[1])
	}
	if pkt.Variables[2].Name != ".1.3.6.1.4.1.5833.2017.6.1.1.2" || pkt.Variables[2].Type != gosnmp.Gauge32 || pkt.Variables[2].Value != uint(101) && pkt.Variables[2].Value != uint32(101) {
		t.Errorf("iswEventSeqId 解碼異常：%#v (type=%T)", pkt.Variables[2], pkt.Variables[2].Value)
	}
	if pkt.Variables[5].Name != ".1.3.6.1.4.1.5833.2017.6.1.1.7" || pkt.Variables[5].Type != gosnmp.IPAddress || pkt.Variables[5].Value != "192.168.10.88" {
		t.Errorf("iswEventUserLoginIp 解碼異常：%#v", pkt.Variables[5])
	}
	if string(pkt.Variables[7].Value.([]byte)) != "admin" {
		t.Errorf("iswEventUserLoginName 解碼異常：%#v", pkt.Variables[7])
	}
}

func TestSendBatch_Concurrency(t *testing.T) {
	port, received, cleanup := startLocalTrapListener(t)
	defer cleanup()

	payload := &schema.TrapPayload{
		TargetNMS:   "127.0.0.1",
		TargetPort:  port,
		LocalBindIP: "127.0.0.1",
		Community:   "public",
		Version:     "v2c",
		SysUptime:   5000,
		TrapOID:     ".1.3.6.1.4.1.5833.2017.8.1.2.2",
		VarBinds: []schema.VarBind{
			{Name: "iswEventSeqId", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.2", Type: "Gauge32", Value: uint32(1)},
			{Name: "iswEventIfIndex", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.4", Type: "Integer", Value: 5},
			{Name: "iswEventTime", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.6", Type: "OctetString", Value: "2026-11-30 16:05:00"},
		},
	}

	const total = 20
	report, err := SendBatch(context.Background(), payload, SendOptions{
		Count:       total,
		Concurrency: 5,
	})
	if err != nil {
		t.Fatalf("SendBatch 失敗：%v", err)
	}
	if report.Success != total || report.Failed != 0 {
		t.Fatalf("預期成功 %d 筆、失敗 0 筆，實際成功 %d、失敗 %d（errs=%v）", total, report.Success, report.Failed, report.Errors)
	}

	var count int
	var mu sync.Mutex
	deadline := time.After(3 * time.Second)
	for count < total {
		select {
		case <-received:
			mu.Lock()
			count++
			mu.Unlock()
		case <-deadline:
			t.Fatalf("併發發送僅收到 %d / %d 筆封包", count, total)
		}
	}
}

func TestParseTrapSuite_ValidationAndDefaults(t *testing.T) {
	suiteJSON := `{
		"name": "GE 埠狀態驗證套件",
		"defaults": {
			"target_nms": "127.0.0.1",
			"target_port": 1162,
			"community": "private",
			"version": "v2c"
		},
		"items": [
			{
				"label": "GE Port LinkDown",
				"count": 2,
				"concurrency": 2,
				"payload": {
					"sys_uptime": 1000,
					"trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.2",
					"varbinds": [
						{"name": "iswEventSeqId", "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.2", "type": "Gauge32", "value": 101}
					]
				}
			},
			{
				"label": "停用項目應略過驗證",
				"enabled": false,
				"payload": {
					"trap_oid": "invalid-oid-when-disabled"
				}
			}
		]
	}`

	suite, err := schema.ParseTrapSuite([]byte(suiteJSON))
	if err != nil {
		t.Fatalf("ParseTrapSuite 失敗：%v", err)
	}
	if suite.Mode != "parallel" {
		t.Errorf("未指定 mode 時預設應為 parallel，實際：%q", suite.Mode)
	}
	if suite.Items[0].Payload.TargetNMS != "127.0.0.1" || suite.Items[0].Payload.TargetPort != 1162 || suite.Items[0].Payload.Community != "private" {
		t.Errorf("未正確繼承 defaults 欄位：%+v", suite.Items[0].Payload)
	}
	if !suite.Items[0].IsEnabled() || suite.Items[1].IsEnabled() {
		t.Errorf("IsEnabled 判定異常：item0=%v item1=%v", suite.Items[0].IsEnabled(), suite.Items[1].IsEnabled())
	}

	invalidCases := []struct {
		name string
		raw  string
	}{
		{
			name: "不支援的執行模式",
			raw:  `{"mode": "burst", "items": [{"payload": {"target_nms": "127.0.0.1", "trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.1"}}]}`,
		},
		{
			name: "全部項目皆停用",
			raw:  `{"mode": "parallel", "items": [{"enabled": false, "payload": {"target_nms": "127.0.0.1", "trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.1"}}]}`,
		},
		{
			name: "delay_ms 為負數",
			raw:  `{"mode": "sequential", "items": [{"delay_ms": -10, "payload": {"target_nms": "127.0.0.1", "trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.1"}}]}`,
		},
		{
			name: "interval_ms 為負數",
			raw:  `{"mode": "parallel", "items": [{"interval_ms": -1, "payload": {"target_nms": "127.0.0.1", "trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.1"}}]}`,
		},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, parseErr := schema.ParseTrapSuite([]byte(tc.raw)); parseErr == nil {
				t.Fatalf("案例 %q 預期驗證失敗，但卻通過", tc.name)
			}
		})
	}
}

func TestSendSuite_ParallelAndSequential_Loopback(t *testing.T) {
	const (
		linkUpOID   = ".1.3.6.1.4.1.5833.2017.8.1.2.1"
		linkDownOID = ".1.3.6.1.4.1.5833.2017.8.1.2.2"
	)

	makeSuite := func(port uint16, mode string, secondDelayMs int) *schema.TrapSuite {
		disabled := false
		return &schema.TrapSuite{
			Name: "GE 埠雙 Trap 套件測試",
			Mode: mode,
			Defaults: &schema.SuiteDefaults{
				TargetNMS:   "127.0.0.1",
				TargetPort:  port,
				LocalBindIP: "127.0.0.1",
				Community:   "public",
				Version:     "v2c",
			},
			Items: []schema.SuiteItem{
				{
					Label:       "iswTrapEvtGEPortLinkdown",
					Count:       1,
					Concurrency: 1,
					Payload: schema.TrapPayload{
						SysUptime: 1001,
						TrapOID:   linkDownOID,
						VarBinds: []schema.VarBind{
							{Name: "iswEventSeqId", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.2", Type: "Gauge32", Value: uint32(301)},
							{Name: "iswEventIfIndex", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.4", Type: "Integer", Value: 1},
							{Name: "iswEventTime", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.6", Type: "OctetString", Value: "2026-11-30 16:40:00"},
						},
					},
				},
				{
					Label:   "略過項目",
					Enabled: &disabled,
					Payload: schema.TrapPayload{
						TrapOID: ".1.3.6.1.4.1.5833.2017.8.1.2.99",
					},
				},
				{
					Label:       "iswTrapEvtGEPortLinkup",
					Count:       1,
					Concurrency: 1,
					DelayMs:     secondDelayMs,
					Payload: schema.TrapPayload{
						SysUptime: 1002,
						TrapOID:   linkUpOID,
						VarBinds: []schema.VarBind{
							{Name: "iswEventSeqId", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.2", Type: "Gauge32", Value: uint32(302)},
							{Name: "iswEventIfIndex", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.4", Type: "Integer", Value: 1},
							{Name: "iswEventTime", OID: ".1.3.6.1.4.1.5833.2017.6.1.1.6", Type: "OctetString", Value: "2026-11-30 16:40:01"},
						},
					},
				},
			},
		}
	}

	t.Run("parallel 模式", func(t *testing.T) {
		port, received, cleanup := startLocalTrapListener(t)
		defer cleanup()

		report, err := SendSuite(context.Background(), makeSuite(port, "parallel", 0))
		if err != nil {
			t.Fatalf("SendSuite(parallel) 失敗：%v", err)
		}
		if report.Mode != "parallel" || report.TotalItems != 2 || report.TotalSent != 2 || report.TotalFailed != 0 {
			t.Fatalf("parallel 回報異常：%+v", report)
		}
		if len(report.Results) != 2 || report.Results[0].Index != 0 || report.Results[1].Index != 2 {
			t.Fatalf("結果索引順序異常：%+v", report.Results)
		}

		seen := make(map[string]bool)
		deadline := time.After(3 * time.Second)
		for len(seen) < 2 {
			select {
			case pkt := <-received:
				if len(pkt.Variables) >= 2 && pkt.Variables[1].Name == SnmpTrapOID {
					if oid, ok := pkt.Variables[1].Value.(string); ok {
						seen[oid] = true
					}
				}
			case <-deadline:
				t.Fatalf("parallel 模式等待 Trap 逾時，已收到：%v", seen)
			}
		}
		if !seen[linkDownOID] || !seen[linkUpOID] {
			t.Fatalf("parallel 模式未收到完整 OID，實際：%v", seen)
		}
	})

	t.Run("sequential 模式", func(t *testing.T) {
		port, received, cleanup := startLocalTrapListener(t)
		defer cleanup()

		report, err := SendSuite(context.Background(), makeSuite(port, "sequential", 80))
		if err != nil {
			t.Fatalf("SendSuite(sequential) 失敗：%v", err)
		}
		if report.Mode != "sequential" || report.TotalItems != 2 || report.TotalSent != 2 || report.TotalFailed != 0 {
			t.Fatalf("sequential 回報異常：%+v", report)
		}
		if report.Duration < 70*time.Millisecond {
			t.Errorf("sequential 模式預期至少延遲 70ms，實際耗時：%v", report.Duration)
		}

		var order []string
		deadline := time.After(3 * time.Second)
		for len(order) < 2 {
			select {
			case pkt := <-received:
				if len(pkt.Variables) >= 2 && pkt.Variables[1].Name == SnmpTrapOID {
					if oid, ok := pkt.Variables[1].Value.(string); ok {
						order = append(order, oid)
					}
				}
			case <-deadline:
				t.Fatalf("sequential 模式等待 Trap 逾時，已收到：%v", order)
			}
		}
		if order[0] != linkDownOID || order[1] != linkUpOID {
			t.Fatalf("sequential 模式到達順序異常，預期 [%s, %s]，實際 %v", linkDownOID, linkUpOID, order)
		}
	})
}
