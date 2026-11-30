# SNMP Trap 模擬器（Go 單一執行檔版）

一套高效能、編譯後為**單一靜態執行檔（Single Binary）** 的 SNMP Trap 主動推播模擬與 MIB 解析工具，用於在無實體網路設備的環境下，驗證網路管理系統（NMS）的私有 MIB 解析、Trap 接收與告警關聯／觸發規則。

---

## 核心需求與架構

- **專注主動推播（Active Push）**：聚焦 SNMP Trap 發送與驗證，排除 Polling（SNMP GET/Response）功能。
- **零依賴單一執行檔**：後端使用 Go 搭配 [`github.com/gosnmp/gosnmp`](https://github.com/gosnmp/gosnmp)，透過 `//go:embed` 直接將前端網頁 `mib-oid-viewer.html` 內嵌至執行檔中，編譯後可在 Linux / macOS / Windows 隨處執行。
- **三層解耦設計**：
  1. **前端 MIB 解析與劇本組裝層（`mib-oid-viewer.html`）**：支援單一 `.mib` / `.txt` 檔或整個 MIB 資料夾跨檔解析 `IMPORTS`、`TEXTUAL-CONVENTION`、過濾 Trap 節點，並產生單一 JSON 劇本或 `.suite.json` 多劇本套件。
  2. **Trap 組裝與 BER 編碼層（`internal/schema`、`internal/sender`）**：嚴格驗證欄位與數值範圍，依 RFC 3416 規範組裝變數順序，並由 `gosnmp` 自動完成 ASN.1 BER 編碼。
  3. **高併發發送與內建 Web UI 層（`internal/webui`、`cmd/trap-sim`）**：支援 Goroutine 併發壓測、多劇本套件執行（`parallel` / `sequential`）與內建 `TrapListener` 自收驗證。

---

## 主要功能

- **MIB 解析與 Trap 過濾**：
  - 支援單一 MIB 檔案與整個 MIB 資料夾上傳，跨檔解析 `MODULE-IDENTITY`、`OBJECT IDENTIFIER`、`OBJECT-TYPE`、`NOTIFICATION-TYPE`（SNMPv2c）與 `TRAP-TYPE`（SNMPv1）。
  - 自動帶出 Trap 關聯的 `OBJECTS { ... }` / `VARIABLES { ... }` 變數、對應 OID、SNMP 資料型態映射與 `TEXTUAL-CONVENTION` 枚舉下拉選單。
- **RFC 3416 標準封包與型態檢查**：
  - SNMPv2c Trap 嚴格依序組裝 `sysUpTime.0`（`.1.3.6.1.2.1.1.3.0`）、`snmpTrapOID.0`（`.1.3.6.1.6.3.1.1.4.1.0`）與自訂 `varbinds`。
  - 支援 8 種標準型態映射（`Integer`、`OctetString`、`ObjectIdentifier`、`IPAddress`、`Counter32`、`Gauge32`、`TimeTicks`、`Counter64`），並進行整數範圍與 IPv4/OID 格式檢查。
- **多模式執行**：
  - **內建 Web UI 模式（`-web`）**：瀏覽器一站完成 MIB 解析、填寫測試值、即時發送、壓測與本機監聽驗證面板自收。
  - **多劇本測試佇列（`TrapSuite` / `.suite.json`）**：支援 **同時併發（`parallel`）** 模擬多告警風暴，或 **依序執行（`sequential` + `delay_ms`）** 模擬斷線後恢復等關聯情境，並支援 `.suite.json` 匯出與匯入。
  - **高併發 CLI 壓測與本機監聽**：支援 `-count`、`-concurrency`、`-interval`、`-target`／`-port`／`-local-ip` 覆寫，以及 `-listen` 本機自收除錯。

---

## 安裝與首次部署方式（依環境自行選擇）

本專案同時支援**已安裝 Go 的開發者**與**未安裝 Go 的測試人員／目標主機**，可依需求選擇以下任一方式（詳細建置與網路權限說明請見 [requirement.txt](requirement.txt)）：

| 使用情境 | 所需環境 | 取得與執行方式 |
| :--- | :--- | :--- |
| **方案一：已安裝 Go 的開發者**（從原始碼建置） | Go >= `1.26.2` | `git clone` 後執行 `go mod download` 與 `CGO_ENABLED=0 go build` |
| **方案二 A：未安裝 Go，需完整收發 Trap 與 Web UI** | 無（零依賴） | 從 GitHub Releases 下載對應作業系統的單一靜態執行檔直接執行 |
| **方案二 B：未安裝 Go，僅需解析 MIB 與匯出劇本** | 僅需瀏覽器 | 下載 `mib-oid-viewer.html` 直接雙擊開啟（離線解析／匯出 JSON） |

---

### 方案一：已安裝 Go 的開發者（基本原始碼建置）

1. **取得原始碼並下載相依套件**（由 `go.mod` 與 `go.sum` 鎖定版本）：
   ```bash
   git clone https://github.com/japen0617/mib-analytics.git
   cd mib-analytics
   go mod download
   ```
2. **執行單元測試與本機迴路驗證**：
   ```bash
   go test -count=1 -v ./...
   ```
3. **編譯單一靜態執行檔**（會自動透過 `//go:embed` 內嵌 `mib-oid-viewer.html`）：
   ```bash
   # 編譯本機版本
   CGO_ENABLED=0 go build -o trap-sim ./cmd/trap-sim
   ```
4. **（維護者用）一次打包全平台執行檔至 `dist/`**：
   ```bash
   ./scripts/build-all.sh
   ```
   將一次產出 macOS（ARM64 / Intel）、Linux（amd64 / arm64）與 Windows（amd64）五個零依賴執行檔，便於上傳至 GitHub Releases 分發。

---

### 方案二：未安裝 Go 的使用者（免環境直接用）

* **完整功能（含 CLI 發送、併發壓測與 `-web` 網頁一站式發送／監聽）**：
  1. 前往 GitHub Releases 下載對應作業系統的預編譯單一執行檔（不需安裝 Go、Python 或 Node.js）：
     - macOS Apple Silicon：`trap-sim-darwin-arm64`
     - macOS Intel：`trap-sim-darwin-amd64`
     - Linux x86_64：`trap-sim-linux-amd64`
     - Linux ARM64：`trap-sim-linux-arm64`
     - Windows x86_64：`trap-sim-windows-amd64.exe`
  2. macOS / Linux 首次執行前先賦予執行權限（可依需求改名為 `trap-sim`）：
     ```bash
     chmod +x trap-sim-linux-amd64
     ./trap-sim-linux-amd64 -web 127.0.0.1:8080
     ```
     Windows 可直接於終端機執行 `trap-sim-windows-amd64.exe -web 127.0.0.1:8080`。
* **僅需離線解析 MIB 並匯出 JSON／`.suite.json` 劇本**：
  直接下載專案中的 `mib-oid-viewer.html` 並用瀏覽器雙擊開啟即可（功能與限制詳見下方專章）。

---

## 使用方式

### 模式 A：內建 Web UI 一站式操作（推薦）
```bash
./trap-sim -web 127.0.0.1:8080
```
啟動後用瀏覽器開啟 `http://127.0.0.1:8080`：
1. 點擊 **「啟動監聽」**（預設 `127.0.0.1:1162`）即可在本機自收驗證，或直接將目標指向真實 NMS（Port `162`）。
2. 上傳單一 `.mib` 檔或整個 MIB 資料夾，勾選 **「只顯示 Trap 節點」**。
3. 點擊任一 Trap 的 **「組裝劇本」**，填入數值後可選擇 **「立即發送 Trap」** 或 **「加入測試佇列」**。
4. 在 **「多劇本測試佇列（Suite）」** 中切換 `parallel`／`sequential`、調整延遲與次數，點擊 **「執行全部劇本」**，並可匯出／匯入 `.suite.json`。

### 模式 B：CLI 單一劇本與壓測模式
```bash
# 啟動本機監聽驗證（收到指定筆數或按 Ctrl+C 結束）
./trap-sim -listen 127.0.0.1:1162

# 發送單一劇本
./trap-sim -file examples/imp_hf528_port_linkdown.json

# 併發壓測並臨時覆寫目標 NMS
./trap-sim -file examples/imp_hf528_user_login.json -target 192.168.10.50 -port 162 -count 100 -concurrency 10 -interval 50ms
```

### 模式 C：CLI 多劇本套件模式（`-suite`）
```bash
# 依序執行套件（預設依檔案內的 mode）
./trap-sim -suite examples/ge_port_suite.json

# 於命令列覆寫為同時併發模式並指定目標 NMS
./trap-sim -suite examples/ge_port_suite.json -mode parallel -target 192.168.10.50 -port 162
```

---

## 未啟動 Web 服務時，純開啟網頁的功能與限制

專案目錄中的 `mib-oid-viewer.html` 同時支援 **直接以瀏覽器雙擊離線開啟**（不啟動 `./trap-sim -web`）。啟動時前端會自動偵測 `GET /api/health`；若未連線到 Go 後端，系統會自動切換為純離線模式：

### 1. 純網頁離線模式「可使用」的功能
- **MIB 解析與 OID 展開**：完整支援單一 `.mib` / `.txt` 檔案與整個 MIB 資料夾跨檔解析、搜尋及「只顯示 Trap 節點」篩選。
- **單一 Trap 劇本組裝與匯出**：可開啟對話框編輯目標設定與 `varbinds`（含 MIB 枚舉快速選擇），即時檢查格式並 **複製 JSON** 或 **下載 `.json` 劇本**。
- **多劇本佇列離線編排與匯入／匯出**：可將多個 Trap 加入測試佇列、調整 `parallel`／`sequential` 模式、修改各筆次數／併發／延遲毫秒與順序，並 **匯出／匯入 `.suite.json`** 套件檔，提供給 CLI（`./trap-sim -file` / `./trap-sim -suite`）使用。

### 2. 純網頁離線模式的「限制」
- **無法直接發送或監聽 UDP 封包**：基於瀏覽器安全沙箱限制，JavaScript 無法直接建立底層 UDP Socket，也無法指定或綁定本機網卡來源 IP（`local_bind_ip`）。
- **自動隱藏後端連動介面**：離線開啟時會自動隱藏以下功能區塊，必須透過 `./trap-sim -web` 啟動本機 Go 引擎才會啟用：
  - 頂部「已連線至本機 Go 發送引擎」狀態徽章
  - 劇本對話框內的壓測參數區與 **「立即發送 Trap」** 按鈕
  - 佇列面板的 **「套用本機監聽位址」** 與 **「執行全部劇本」** 按鈕
  - 下方的 **「本機 Trap 監聽驗證面板」**

---

## 專案目錄結構

```text
.
├── go.mod                      # Go 模組與 gosnmp 相依定義
├── go.sum                      # 相依校驗雜湊
├── requirement.txt             # 首次建置與部署環境需求清單
├── README.md                   # 專案說明與使用指南
├── Gemini.md                   # 系統設計規範與開發里程碑
├── mib-oid-viewer.html         # 離線 MIB 解析與 Web UI 前端頁面（go:embed 來源）
├── webui_embed.go              # 使用 go:embed 內嵌前端網頁
├── cmd/
│   └── trap-sim/
│       └── main.go             # CLI 進入點（-file、-suite、-listen、-web）
├── scripts/
│   └── build-all.sh            # 跨平台靜態執行檔批次打包腳本（輸出至 dist/）
├── internal/
│   ├── schema/
│   │   └── payload.go          # TrapPayload 與 TrapSuite 資料結構與驗證
│   ├── sender/
│   │   ├── trap_sender.go      # gosnmp 封裝、型態映射、SendBatch 與 SendSuite
│   │   └── trap_sender_test.go # 單元測試與本機 UDP 迴路整合測試
│   └── webui/
│       ├── server.go           # 本機 HTTP API 與內建 TrapListener 管理
│       └── server_test.go      # Web API 與雙模式套件端對端測試
└── examples/
    ├── sample_trap.json        # 單一 Trap 劇本範例
    ├── imp_hf528_port_linkdown.json
    ├── imp_hf528_user_login.json
    └── ge_port_suite.json      # 多劇本測試套件範例
```

> 註：測試用私有或第三方 `.mib` 檔案與 `mibs/` 資料夾已列入 `.gitignore`，不會納入 Git 版控；請自行將設備 MIB 檔案放於本機資料夾後透過網頁匯入解析。
