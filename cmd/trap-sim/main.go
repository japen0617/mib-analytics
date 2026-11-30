package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gosnmp/gosnmp"

	snmptrapsim "snmp-trap-sim"
	"snmp-trap-sim/internal/schema"
	"snmp-trap-sim/internal/sender"
	"snmp-trap-sim/internal/webui"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	fs := flag.NewFlagSet("trap-sim", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	filePath := fs.String("file", "", "JSON Trap 劇本檔案路徑")
	suitePath := fs.String("suite", "", "多劇本測試套件（.suite.json）檔案路徑")
	modeOverride := fs.String("mode", "", "覆寫套件執行模式（parallel 或 sequential）")
	targetOverride := fs.String("target", "", "覆寫目標 NMS IP 或主機名稱")
	portOverride := fs.Int("port", 0, "覆寫目標 UDP 連接埠（1 ~ 65535）")
	localIPOverride := fs.String("local-ip", "", "覆寫本機綁定來源 IP（傳入空字串可改為系統自動選取）")
	count := fs.Int("count", 1, "發送總次數（壓測用）")
	concurrency := fs.Int("concurrency", 1, "併發發送的 Goroutine 數量")
	interval := fs.Duration("interval", 0, "每個工作執行緒每次發送間隔（例如 50ms、1s）")
	listenAddr := fs.String("listen", "", "啟動本機 Trap 監聽驗證模式（例如 127.0.0.1:1162）")
	listenMax := fs.Int("listen-max", 0, "監聽模式下收到指定筆數後自動結束（0 代表持續監聽）")
	webAddr := fs.String("web", "", "啟動內建本機 Web UI 模式（例如 127.0.0.1:8080）")

	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "SNMP Trap 模擬器（Go 單一執行檔版）\n\n使用方式：\n")
		fmt.Fprintf(os.Stderr, "  網頁模式：trap-sim -web 127.0.0.1:8080\n")
		fmt.Fprintf(os.Stderr, "  發送模式：trap-sim -file examples/imp_hf528_port_linkdown.json\n")
		fmt.Fprintf(os.Stderr, "  壓測模式：trap-sim -file examples/imp_hf528_port_linkdown.json -count 100 -concurrency 10\n")
		fmt.Fprintf(os.Stderr, "  套件模式：trap-sim -suite examples/ge_port_suite.json -mode parallel\n")
		fmt.Fprintf(os.Stderr, "  監聽驗證：trap-sim -listen 127.0.0.1:1162\n\n參數說明：\n")
		fs.PrintDefaults()
	}

	if err := fs.Parse(args); err != nil {
		return 2
	}

	visited := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) {
		visited[f.Name] = true
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *webAddr != "" {
		srv := webui.NewServer(snmptrapsim.EmbeddedViewerHTML)
		displayURL := *webAddr
		if len(displayURL) > 0 && displayURL[0] == ':' {
			displayURL = "127.0.0.1" + displayURL
		}
		fmt.Printf("SNMP Trap 模擬器 Web UI 已啟動：http://%s\n", displayURL)
		fmt.Println("請使用瀏覽器開啟上述網址，即可在網頁中解析 MIB、直接發送 Trap 與監聽驗證（按 Ctrl+C 結束）...")
		if err := srv.Run(ctx, *webAddr); err != nil {
			fmt.Fprintf(os.Stderr, "錯誤：Web UI 伺服器異常結束：%v\n", err)
			return 1
		}
		fmt.Println("\nWeb UI 伺服器已關閉。")
		return 0
	}

	if *listenAddr != "" {
		if err := runListener(ctx, *listenAddr, *listenMax); err != nil {
			fmt.Fprintf(os.Stderr, "錯誤：%v\n", err)
			return 1
		}
		return 0
	}

	if *suitePath != "" {
		return runSuiteMode(ctx, *suitePath, visited, *modeOverride, *targetOverride, *portOverride, *localIPOverride)
	}

	if *filePath == "" {
		fmt.Fprintln(os.Stderr, "錯誤：請使用 -file 指定 JSON 劇本檔案、-suite 指定多劇本套件檔案、-listen 啟動監聽模式，或 -web 啟動網頁模式。")
		fs.Usage()
		return 2
	}

	payload, err := schema.LoadTrapPayload(*filePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "錯誤：%v\n", err)
		return 1
	}

	if visited["target"] {
		payload.TargetNMS = *targetOverride
	}
	if visited["port"] {
		if *portOverride <= 0 || *portOverride > 65535 {
			fmt.Fprintf(os.Stderr, "錯誤：-port 必須介於 1 ~ 65535 之間，收到 %d\n", *portOverride)
			return 2
		}
		payload.TargetPort = uint16(*portOverride)
	}
	if visited["local-ip"] {
		payload.LocalBindIP = *localIPOverride
	}

	if err := payload.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "錯誤：套用參數覆寫後劇本驗證失敗：%v\n", err)
		return 1
	}

	if *count <= 0 {
		fmt.Fprintf(os.Stderr, "錯誤：-count 必須大於 0，收到 %d\n", *count)
		return 2
	}
	if *concurrency <= 0 {
		fmt.Fprintf(os.Stderr, "錯誤：-concurrency 必須大於 0，收到 %d\n", *concurrency)
		return 2
	}
	if *interval < 0 {
		fmt.Fprintf(os.Stderr, "錯誤：-interval 不可為負數\n")
		return 2
	}

	localBindDesc := payload.LocalBindIP
	if localBindDesc == "" {
		localBindDesc = "系統自動選取"
	}

	fmt.Printf("準備發送 SNMP %s Trap\n", payload.Version)
	fmt.Printf("  目標 NMS   ：%s:%d\n", payload.TargetNMS, payload.TargetPort)
	fmt.Printf("  來源綁定 IP：%s\n", localBindDesc)
	fmt.Printf("  Trap OID   ：%s\n", payload.TrapOID)
	fmt.Printf("  VarBinds 數：%d\n", len(payload.VarBinds))
	fmt.Printf("  發送規劃   ：共 %d 筆，併發 %d 執行緒\n", *count, *concurrency)

	report, err := sender.SendBatch(ctx, payload, sender.SendOptions{
		Count:       *count,
		Concurrency: *concurrency,
		Interval:    *interval,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "錯誤：執行發送失敗：%v\n", err)
		return 1
	}

	rate := 0.0
	if report.Duration > 0 {
		rate = float64(report.Success) / report.Duration.Seconds()
	}

	fmt.Printf("\n發送完成：總計 %d 筆｜成功 %d 筆｜失敗 %d 筆｜耗時 %s｜吞吐量 %.1f traps/s\n",
		report.Total, report.Success, report.Failed, report.Duration.Round(time.Millisecond), rate)

	if len(report.Errors) > 0 {
		fmt.Fprintln(os.Stderr, "\n失敗詳情（最多顯示前 20 筆）：")
		for idx, sendErr := range report.Errors {
			fmt.Fprintf(os.Stderr, "  [%d] %v\n", idx+1, sendErr)
		}
	}

	if report.Failed > 0 {
		return 1
	}
	return 0
}

func runSuiteMode(
	ctx context.Context,
	suitePath string,
	visited map[string]bool,
	modeOverride string,
	targetOverride string,
	portOverride int,
	localIPOverride string,
) int {
	suite, err := schema.LoadTrapSuite(suitePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "錯誤：%v\n", err)
		return 1
	}

	if visited["mode"] {
		suite.Mode = modeOverride
	}
	if visited["port"] {
		if portOverride <= 0 || portOverride > 65535 {
			fmt.Fprintf(os.Stderr, "錯誤：-port 必須介於 1 ~ 65535 之間，收到 %d\n", portOverride)
			return 2
		}
	}

	if suite.Defaults != nil {
		if visited["target"] {
			suite.Defaults.TargetNMS = targetOverride
		}
		if visited["port"] {
			suite.Defaults.TargetPort = uint16(portOverride)
		}
		if visited["local-ip"] {
			suite.Defaults.LocalBindIP = localIPOverride
		}
	}
	for idx := range suite.Items {
		if visited["target"] {
			suite.Items[idx].Payload.TargetNMS = targetOverride
		}
		if visited["port"] {
			suite.Items[idx].Payload.TargetPort = uint16(portOverride)
		}
		if visited["local-ip"] {
			suite.Items[idx].Payload.LocalBindIP = localIPOverride
		}
	}

	if err := suite.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "錯誤：套用參數覆寫後套件驗證失敗：%v\n", err)
		return 1
	}

	suiteName := suite.Name
	if suiteName == "" {
		suiteName = suitePath
	}

	enabledItems := 0
	for _, item := range suite.Items {
		if item.IsEnabled() {
			enabledItems++
		}
	}

	fmt.Printf("準備執行多劇本 SNMP Trap 測試套件\n")
	fmt.Printf("  套件名稱  ：%s\n", suiteName)
	fmt.Printf("  執行模式  ：%s\n", suite.Mode)
	fmt.Printf("  啟用項目數：%d / %d\n", enabledItems, len(suite.Items))

	report, err := sender.SendSuite(ctx, suite)
	if err != nil {
		fmt.Fprintf(os.Stderr, "錯誤：執行多劇本套件失敗：%v\n", err)
		return 1
	}

	fmt.Println("\n各項目執行明細：")
	for _, res := range report.Results {
		statusText := "成功"
		if !res.OK {
			statusText = "失敗"
		}
		fmt.Printf("  [#%d] %-28s｜OID=%s｜狀態=%s｜成功 %d/%d（失敗 %d）｜耗時 %s\n",
			res.Index+1, res.Label, res.TrapOID, statusText,
			res.Success, res.Total, res.Failed, res.Duration.Round(time.Millisecond))
		for errIdx, itemErr := range res.Errors {
			fmt.Fprintf(os.Stderr, "       錯誤[%d]：%v\n", errIdx+1, itemErr)
		}
	}

	fmt.Printf("\n套件執行完成（模式：%s）：總項目 %d 項｜總成功 %d 筆｜總失敗 %d 筆｜總耗時 %s\n",
		report.Mode, report.TotalItems, report.TotalSent, report.TotalFailed, report.Duration.Round(time.Millisecond))

	if report.TotalFailed > 0 {
		return 1
	}
	return 0
}

func runListener(ctx context.Context, listenAddr string, maxPackets int) error {
	tl := gosnmp.NewTrapListener()
	tl.Params = gosnmp.Default

	doneByCount := make(chan struct{})
	var receivedCount atomic.Int64
	var closeOnce int32

	tl.OnNewTrap = func(packet *gosnmp.SnmpPacket, addr *net.UDPAddr) {
		seq := receivedCount.Add(1)
		fmt.Printf("\n[收到 Trap #%d] 時間：%s｜來源：%s｜版本：%s｜Community：%s\n",
			seq, time.Now().Format("15:04:05.000"), addr.String(), packet.Version.String(), packet.Community)

		for idx, v := range packet.Variables {
			fmt.Printf("  VarBind[%d] OID=%-34s 型態=%-16s 值=%s\n",
				idx, v.Name, formatAsnType(v.Type), formatPDUValue(v))
		}

		if maxPackets > 0 && int(seq) >= maxPackets {
			if atomic.CompareAndSwapInt32(&closeOnce, 0, 1) {
				close(doneByCount)
			}
		}
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- tl.Listen(listenAddr)
	}()

	select {
	case <-tl.Listening():
		fmt.Printf("本機 SNMP Trap 監聽器已啟動於 %s（按 Ctrl+C 結束）...\n", listenAddr)
	case err := <-errCh:
		return fmt.Errorf("啟動監聽器失敗（%s）：%w", listenAddr, err)
	case <-ctx.Done():
		tl.Close()
		return nil
	}

	select {
	case <-ctx.Done():
		fmt.Println("\n收到中斷訊號，正在關閉監聽器...")
	case <-doneByCount:
		fmt.Printf("\n已收滿 %d 筆 Trap，結束監聽。\n", maxPackets)
	case err := <-errCh:
		if err != nil {
			return fmt.Errorf("監聽過程發生錯誤：%w", err)
		}
	}

	tl.Close()
	return nil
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
		return fmt.Sprintf("%q", string(v))
	default:
		return fmt.Sprintf("%v", v)
	}
}
