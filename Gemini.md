# GEMINI.md - SNMP Trap 模擬器專案規範與開發指引（Go 語言版）

## 1. 專案願景與核心目標
建構一套高效能、編譯後單一執行檔（Single Binary）的 **SNMP Trap 模擬器**，用於在無實體網路設備的環境下，驗證第三方網路管理系統（NMS）的私有 MIB 解析、Trap 接收與告警觸發規則。

* **核心定位**：專注於主動推播（Active Push）的 SNMP Trap 模擬，排除 Polling（SNMP GET/Response）功能。
* **技術選型與部署特性**：
  * 核心後端採用 **Go 語言**搭配 **`github.com/gosnmp/gosnmp`** 函式庫，透過 `go.mod` 管理相依性，無需建立 Python 虛擬環境。
  * 部署階段透過 `go build` 編譯為單一可執行檔，在目標測試機（Linux / macOS / Windows）上達到**完全零依賴、隨處可跑**。
* **整合目標**：前端無縫銜接既有的離線 MIB 解析工具（`MIB Analytics`），後端支援單一及多設備 IP 併發告警風暴模擬。

---

## 2. 系統架構與模組劃分

本專案採用三層解耦架構，模組間透過標準 JSON 格式進行資料交換，並支援 **CLI 純指令模式** 與 **內建本機 Web UI 模式（`go:embed` 單一執行檔整合）**：

```text
[ 前端：MIB Analytics (離線網頁 / 內嵌 Web UI) ] ──(JSON 劇本 / 本機 HTTP API)──> [ 核心：Go Trap 組裝器 (gosnmp) ] ──(UDP 封包 / Goroutines)──> [ 目標 NMS ]
```

1. **MIB 解析與劇本組裝層（`mib-oid-viewer.html`）**
   * 負責匯入 `.mib` / `.txt` 檔案，處理 `IMPORTS` 依賴與 `TEXTUAL-CONVENTION` 型態並展開為完整的 Numeric OID。
   * 自動過濾出 `TRAP-TYPE`（v1）與 `NOTIFICATION-TYPE`（v2c）節點，排除純查詢用的 `OBJECT-TYPE`。
   * 解析 Trap 關聯的 `OBJECTS { ... }` / `VARIABLES { ... }` 變數清單與資料型態（含枚舉提示），供使用者填寫測試值、匯出單一 JSON 劇本，或加入「多劇本測試佇列（Suite）」以匯出／匯入 `.suite.json`，並可於 Web UI 模式下直接呼叫本機 Go API 發送與驗證。
2. **Trap 組裝與封包編碼層（Go 核心模組）**
   * 讀取單一 JSON 劇本或 `.suite.json` 多劇本套件，透過 `gosnmp` 結構體自動完成 ASN.1 BER 編碼與 SNMPv1 / v2c 封包封裝，無需手動計算 TLV 位元組長度。
3. **高併發發送與內嵌 Web 服務層（Go 傳輸與 HTTP 引擎）**
   * 利用 Go 原生的 **Goroutines** 實現高吞吐量併發發送，支援單次觸發、排程壓測、多設備告警風暴模擬，以及多劇本套件（`parallel` 同時併發／`sequential` 依序循序）批次執行。
   * 支援指定本機綁定網卡 IP（`LocalAddr`）或搭配系統虛擬副 IP（IP Alias）模擬多台不同網段設備發送 Trap。
   * 透過 Go 原生 `//go:embed` 將 `mib-oid-viewer.html` 內嵌至單一執行檔中，提供 `-web` 參數啟動本機 HTTP 服務（`/api/health`、`/api/send`、`/api/send-suite`、`/api/listener/*`），讓使用者在瀏覽器內即可一站完成 MIB 解析、多劇本佇列管理、即時發送 Trap 與本機自收驗證，且仍維持**完全零依賴、單一執行檔**部署特性。

---

## 3. 標準資料結構合約（JSON Schema）

### 3.1 單一 Trap 發送劇本（`TrapPayload`）
前後端交接的單一「Trap 發送劇本」必須嚴格遵循以下 JSON 格式，並對應至 Go 的 `TrapPayload` `struct` 定義：

```json
{
  "target_nms": "192.168.10.50",
  "target_port": 162,
  "local_bind_ip": "10.20.30.101",
  "community": "public",
  "version": "v2c",
  "sys_uptime": 123456,
  "trap_oid": ".1.3.6.1.4.1.1916.4.1.0.2",
  "varbinds": [
    {
      "name": "ifIndex",
      "oid": ".1.3.6.1.2.1.2.2.1.1",
      "type": "Integer",
      "value": 1005
    },
    {
      "name": "ifDescr",
      "oid": ".1.3.6.1.2.1.2.2.1.2",
      "type": "OctetString",
      "value": "GigabitEthernet1/0/5"
    },
    {
      "name": "agentAddr",
      "oid": ".1.3.6.1.4.1.1916.4.1.1.1",
      "type": "IPAddress",
      "value": "10.20.30.101"
    }
  ]
}
```

### 3.2 多劇本測試套件（`TrapSuite` / `.suite.json`）
用於一次管理並執行多組 Trap 劇本（例如連接埠斷線後恢復、多告警同時併發壓測）的標準套件格式：

* `name`（`string`）：測試套件名稱。
* `mode`（`string`）：執行模式，支援 `"parallel"`（預設，各啟用劇本同時併發）或 `"sequential"`（依陣列順序逐筆執行）。
* `defaults`（選用物件）：共用預設值（`target_nms`、`target_port`、`local_bind_ip`、`community`、`version`）；若個別 `items[].payload` 欄位留空或為 `0`，驗證階段將自動套用此處預設值。
* `items`（陣列）：測試劇本項目清單，每筆包含：
  * `label`（`string`）：劇本顯示名稱。
  * `enabled`（`bool`，選用，預設 `true`）：是否啟用此筆劇本；停用項目將略過發送。
  * `count`（`int`）：此劇本發送總次數（預設 `1`）。
  * `concurrency`（`int`）：此劇本內部併發 Worker 數（預設 `1`）。
  * `interval_ms`（`int`）：此劇本每次發送間隔毫秒數（不可為負數）。
  * `delay_ms`（`int`）：開始發送此劇本前的延遲毫秒數（不可為負數）。
  * `payload`（`TrapPayload`）：完全符合第 3.1 節定義的單一 Trap 劇本物件。

```json
{
  "name": "IMP_HF528 GE 連接埠告警測試套件",
  "mode": "sequential",
  "defaults": {
    "target_nms": "127.0.0.1",
    "target_port": 1162,
    "local_bind_ip": "",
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
        "target_nms": "127.0.0.1",
        "target_port": 1162,
        "local_bind_ip": "",
        "community": "public",
        "version": "v2c",
        "sys_uptime": 864000,
        "trap_oid": ".1.3.6.1.4.1.5833.2017.8.1.2.2",
        "varbinds": [
          {
            "name": "iswEventSeqId",
            "oid": ".1.3.6.1.4.1.5833.2017.6.1.1.2",
            "type": "Gauge32",
            "value": 101
          }
        ]
      }
    }
  ]
}
```

---

## 4. Go 語言與 `gosnmp` 實作規範

### 4.1 專案目錄結構
```text
snmp-trap-sim/
├── go.mod                  # Go 模組與 gosnmp 版本鎖定
├── go.sum                  # 依賴校驗雜湊
├── Gemini.md               # 本專案開發規範文件
├── mib-oid-viewer.html     # 離線 MIB 解析與 Trap 劇本組裝／發送網頁（同時透過 go:embed 內嵌）
├── webui_embed.go          # 使用 go:embed 內嵌 mib-oid-viewer.html 的單一來源封裝
├── cmd/
│   └── trap-sim/
│       └── main.go         # CLI 進入點（單一劇本／多劇本套件發送、本機監聽、內建 Web UI 模式）
├── internal/
│   ├── schema/
│   │   └── payload.go      # TrapPayload、VarBind 與 TrapSuite 的 Go Struct 定義與驗證
│   ├── sender/
│   │   └── trap_sender.go  # gosnmp 封裝、型態映射、併發發送（SendBatch）與多劇本套件引擎（SendSuite）
│   └── webui/
│       └── server.go       # 本機 Web UI 伺服器（/api/health、/api/send、/api/send-suite、/api/listener/*）
└── examples/
    ├── sample_trap.json    # 測試用單一 Trap 劇本範例
    └── ge_port_suite.json  # 多劇本測試套件範例（GE 連接埠 LinkDown / LinkUp）
```

### 4.2 SNMPv2c Trap 變數順序規範（RFC 3416）
在組裝 `gosnmp.SnmpTrap` 的 `Variables` 切片（Slice）時，必須嚴格遵守以下順序：
1. **第 1 個元素（固定）**：`sysUpTime.0`（`.1.3.6.1.2.1.1.3.0`），型態為 `gosnmp.TimeTicks`（`uint32`）。
2. **第 2 個元素（固定）**：`snmpTrapOID.0`（`.1.3.6.1.6.3.1.1.4.1.0`），型態為 `gosnmp.ObjectIdentifier`（`string`），值為劇本的 `trap_oid`。
3. **第 3 個元素起（自訂）**：依序遍歷 JSON 中的 `varbinds` 陣列並映射至對應的 `gosnmp.Asn1BER` 型態。

### 4.3 資料型態映射對照表（JSON -> `gosnmp`）
| JSON `type` 字串 | `gosnmp.Asn1BER` 常數 | Go 預期底層型別 | 說明 |
| :--- | :--- | :--- | :--- |
| `Integer` | `gosnmp.Integer` | `int` | 32 位元有號整數 |
| `OctetString` | `gosnmp.OctetString` | `string` / `[]byte` | 字串或原始位元組 |
| `ObjectIdentifier` | `gosnmp.ObjectIdentifier` | `string` | 完整點分十進位 OID |
| `IPAddress` | `gosnmp.IPAddress` | `string` | IPv4 位址字串（如 `"10.0.0.1"`） |
| `Counter32` | `gosnmp.Counter32` | `uint32` | 32 位元無號計數器 |
| `Gauge32` | `gosnmp.Gauge32` | `uint32` | 32 位元無號量表值 |
| `TimeTicks` | `gosnmp.TimeTicks` | `uint32` | 單位為百分之一秒（1/100s） |
| `Counter64` | `gosnmp.Counter64` | `uint64` | 64 位元無號計數器 |

### 4.4 內建 Web UI 模式與本機 HTTP API 規範（`-web`）
執行 `./trap-sim -web 127.0.0.1:8080` 時，由 Go 啟動本機 HTTP 服務並直接提供內嵌的 `mib-oid-viewer.html`：
* `GET /`：回傳內嵌的網頁介面；前端自動偵測 `GET /api/health`，連線成功時啟用即時發送、多劇本佇列執行與本機監聽驗證面板，離線雙擊開啟時則自動退回純解析、佇列編輯與匯出 JSON／`.suite.json` 模式。
* `GET /api/health`：回傳服務狀態 JSON（`{"ok": true, "mode": "web"}`）。
* `POST /api/send`：接收 `{"payload": <TrapPayload>, "count": 1, "concurrency": 1, "interval_ms": 0}`，呼叫 `sender.SendBatch` 發送真實 SNMP Trap 並回傳成功／失敗筆數、耗時與錯誤詳情。
* `POST /api/send-suite`：接收 `TrapSuite` JSON（以 `UseNumber()` 解析並套用安全上限，如最多 200 筆劇本與 100,000 筆總 Trap 數），呼叫 `sender.SendSuite` 批次發送，並回傳整體統計（`ok`、`mode`、`total_items`、`total_sent`、`total_failed`、`duration_ms`、`error`）與各劇本明細 `results`。
* `POST /api/listener/start` / `POST /api/listener/stop` / `POST /api/listener/clear` / `GET /api/listener/status`：於網頁端控制內建 `gosnmp.TrapListener` 啟停並即時查詢已解碼的接收紀錄，達成單一網頁一站式發送與自收驗證。
* **網頁端「多劇本測試佇列（Suite）」面板**：
  * 於 Trap 建構對話框支援「加入測試佇列」，可累積多組不同 OID 與變數設定的 Trap 劇本。
  * 支援切換套件執行模式（`parallel`／`sequential`）、調整單筆順序（上移／下移／移除）與啟用開關、即時編輯 `count`／`concurrency`／`delay_ms`、匯出／匯入 `.suite.json`，並於 `-web` 模式下支援一鍵套用本機監聽位址與執行全部劇本。

### 4.5 多劇本套件發送引擎與 CLI 參數規範（`SendSuite` & `-suite`）
* **Go 核心引擎（`sender.SendSuite`）**：
  * **`parallel` 模式**：針對套件中每筆啟用（`enabled`）的劇本各啟動獨立 Goroutine 併發執行 `SendBatch`（若設定 `delay_ms` 則於發送前等待），並依原始索引順序安全彙整各筆 `SuiteItemReport`。
  * **`sequential` 模式**：依 `items` 陣列順序逐筆執行啟用劇本，每筆發送前依 `delay_ms` 等待延遲（支援透過 `context.Context` 中斷取消）。
* **CLI 指令參數**：
  * `-suite <file>`：讀取指定 `.suite.json` 多劇本測試套件檔案並執行發送（例如：`./trap-sim -suite examples/ge_port_suite.json`）。
  * `-mode parallel|sequential`：選用參數，於命令列覆寫套件檔內的 `mode` 設定（例如：`./trap-sim -suite examples/ge_port_suite.json -mode parallel`）。
  * 若於命令列同時指定 `-target`、`-port` 或 `-local-ip`，將一併覆寫套用至套件內所有劇本。

---

## 5. 開發規範與 AI 協作準則

* **語言與術語標準**：所有程式碼註解、文件與 CLI 輸出提示一律使用**正體中文（台灣慣用技術術語）**，例如使用「網路」、「封包」、「位元組」、「串流」、「建立」、「品質」。
* **錯誤處理與程式碼品質**：
  * 遵循 Go 標準慣例（`gofmt` 排版），嚴格檢查並回傳所有 `error`，禁止使用 `_` 忽略網路連線或 JSON 解析錯誤。
  * 針對 JSON 反序列化後的數字（預設為 `float64`），在型態轉換層必須進行嚴謹的型別斷言與範圍檢查，避免執行期 Panic。
* **跨平台編譯規範**：
  * 提供標準編譯指令（如 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o trap-sim ./cmd/trap-sim`），確保產出的二進位檔不依賴系統動態連結庫（libc）。

---

## 6. 開發里程碑（Roadmap）
- [x] **Phase 1**：初始化 Go 專案（`go mod init` 與引入 `gosnmp`），建立 `schema/payload.go` 與 `sender/trap_sender.go` 核心發送模組。
- [x] **Phase 2**：完成 CLI 程式（`cmd/trap-sim/main.go`），支援讀取 JSON 劇本發送 SNMPv2c Trap，並透過本機自收與監聽驗證封包格式。
- [x] **Phase 3**：擴充前端 `mib-oid-viewer.html` 的 `NOTIFICATION-TYPE` / `TRAP-TYPE` 過濾器、枚舉提示與 JSON 劇本匯出功能。
- [x] **Phase 4**：加入 Goroutine 併發控制與壓測參數（`-count`、`-concurrency`、`-interval`）支援高吞吐量設備告警壓測。
- [x] **Phase 5**：整合 `go:embed` 內建本機 Web UI 模式（`-web`），支援在網頁端直接發送 Trap、調整壓測參數並透過內建本機監聽面板即時驗證收發結果。
- [x] **Phase 6**：支援多劇本測試套件（`TrapSuite` / `.suite.json`），實作 `sender.SendSuite`（`parallel`／`sequential` 模式）、CLI `-suite`／`-mode` 參數、Web API `POST /api/send-suite` 與網頁端「多劇本測試佇列」面板。