# [F261228962] Implementation Plan

## 目標與範圍
- BDD version: B3
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 全新專案，沒有既有程式碼。Go 1.25，module 名稱 `tradematching`。
- 本功能不含撤單、市價單與吞吐量驗收，但核心介面需讓後續功能直接擴充。

## 技術方案

### 分層
| 套件 | 職責 |
|---|---|
| `internal/decimal` | 精確的定點數值 |
| `internal/matching` | 撮合核心：單執行緒的 `Book`，以及管理多交易對的 `Engine`。不依賴 gRPC |
| `api/matching/v1` | proto 與產生的程式碼 |
| `internal/server` | gRPC 介面：格式檢查、轉換、每條串流的回報佇列 |
| `cmd/matching` | 服務程式 |

### 數值（BR-005、BR-011～BR-014）
- `decimal.Decimal` 是 128 位元無號整數（`hi`、`lo` 兩個 `uint64`），單位為 10^-20。上限 10^38 - 1，小於 2^128。零值代表 0，可直接用 `==` 比較。
- 提供 `Parse(string) (Decimal, error)`、`String()`、`Cmp`、`Sub`、`IsZero`。`Sub` 的前提是被減數不小於減數，違反時 panic（代表核心有錯）。不提供 `Add` 等目前用不到的運算。
- `Parse`：整數 1～18 位；有小數點時，小數 1～20 位；只接受 ASCII 數字與一個小數點，其他一律回錯。補滿為 38 位後拆成兩段 19 位，用 `math/bits` 的 `Mul64`、`Add64` 合成。
- `String`：用 `bits.Div64` 以 10^19 拆成兩段，去除整數前導 0 與小數尾端 0。
- 全程不使用 `float64`，也不使用 `math/big`。

### 撮合核心
- `Book` 只由單一 goroutine 使用，不加鎖。
  - 每一側是依價格排序的價位 slice，最佳價在尾端，用二分搜尋找位置。成交多發生在最佳價附近，插入與移除通常只動到尾端。
  - 每個價位是訂單的雙向鏈結串列，頭端最早受理。部分成交只改數量，不改位置。
- `Engine` 為每個交易對啟動一個 goroutine，擁有該交易對的 `Book`，從有容量上限的 channel 取得整批訂單。同一交易對因此天然有序（BR-008），不同交易對可平行執行（BR-007）。
- 主要介面：
  - `NewEngine(symbols []string) (*Engine, error)`：交易對為空、名稱為空字串或重複時回錯。
  - `HasSymbol(symbol string) bool`
  - `Submit(ctx context.Context, symbol string, sink Sink, orders []Order) error`：channel 已滿時等待，直到 ctx 取消或引擎關閉。呼叫後 `orders` 的所有權交給引擎。
  - `Close()`：停止所有 goroutine 並等待結束。
  - `type Sink interface { Deliver(symbol string, events []Event) }`：**不得阻塞**，也不得在返回後保留 `events`。
- `Order` 為 `{ClientRef uint64, Side, Price, Quantity}`。`Event` 是不含指標的值型別，種類為 `Accepted` 或 `Trade`，欄位為 ClientRef、OrderID、TradeID、Price、Quantity、Remaining。
- 每張訂單先產生 `Accepted`，再依序產生 `Trade`。每筆成交對買賣雙方各產生一個 `Event`，`TradeID` 相同。
- 每批處理完，依 sink 分組後各呼叫一次 `Deliver`，並保持每個 sink 內的事件順序。
- 訂單 ID 為 `本地序號 × 交易對數量 + 交易對索引 + 1`，本地序號從 0 開始。不需跨 goroutine 同步即可保證全服務不重複（BR-006）。
- 成交編號是各交易對從 1 開始的遞增序號（BR-007）。

### gRPC 介面
```proto
service MatchingService {
  rpc Trade(stream TradeRequest) returns (stream TradeResponse);
}
message TradeRequest { repeated Command commands = 1; }
message Command {
  uint64 client_ref = 1;
  string symbol = 2;
  oneof action { NewOrder new_order = 3; }
}
message NewOrder { Side side = 1; string price = 2; string quantity = 3; }
message TradeResponse { repeated Report reports = 1; }
message Report {
  uint64 client_ref = 1;   // 只用於受理與拒絕
  string symbol = 2;
  uint64 order_id = 3;     // 拒絕時為 0
  oneof event { Accepted accepted = 4; Rejected rejected = 5; TradeFill trade = 6; }
}
message Accepted {}
message Rejected { RejectReason reason = 1; }
message TradeFill { uint64 trade_id = 1; string price = 2; string quantity = 3; string remaining = 4; }
enum Side { SIDE_UNSPECIFIED = 0; SIDE_BUY = 1; SIDE_SELL = 2; }
enum RejectReason {
  REJECT_REASON_UNSPECIFIED = 0;
  REJECT_REASON_UNKNOWN_SYMBOL = 1;
  REJECT_REASON_INVALID_SIDE = 2;
  REJECT_REASON_INVALID_PRICE = 3;
  REJECT_REASON_INVALID_QUANTITY = 4;
}
```
- `go_package` 為 `tradematching/api/matching/v1;matchingv1`。
- 使用 `Command` 加 `oneof`，是為了之後撤單能與下單放在同一批並保持順序。
- 檢查順序：交易對、方向、價格、數量，只回報第一個問題。沒有 `action` 的 `Command` 視為未指定方向。方向為未知的 enum 值也視為方向無效。
- 一則訊息的有效訂單依交易對分組後送入 `Engine`，組內保持原順序。拒絕回報由 server 直接放進該串流的佇列，與其他訂單回報之間不保證先後，客戶端以 `client_ref` 對應。

### 串流與慢速接收者（BR-009、BR-010）
- 每條串流有一個 `session`，實作 `Sink`：以 mutex 保護待送佇列，`Deliver` 只複製並附加事件，然後通知傳送 goroutine，不會阻塞撮合。
- 待送回報超過上限時，`session` 標記為溢出並丟棄佇列，handler 回傳 `codes.ResourceExhausted`。上限預設 262,144 筆，可用 `server.Config.MaxPendingReports` 設定；`0` 代表預設值。
- 傳送 goroutine 一次取走整個佇列，每則訊息最多 1,024 筆回報，避免超過 gRPC 預設的 4 MB 訊息上限。
- handler 啟動接收與傳送兩個 goroutine，並等待：串流 context 結束、接收錯誤、傳送錯誤或溢出。傳送 goroutine 可能卡在流量控制，要等 handler 返回才會解除，所以 handler **不得等待它結束**。
- 客戶端半關閉（`CloseSend`）後，串流仍繼續傳送回報，直到客戶端取消。這個行為寫在 proto 註解中。
- 串流結束後 `session` 關閉，之後的 `Deliver` 直接丟棄；掛單仍留在 `Book`。

### 服務程式（FR-001）
- `cmd/matching`：旗標 `-listen`（預設 `127.0.0.1:50051`）與 `-symbols`（逗號分隔，必填）。
- 邏輯放在 `run(ctx context.Context, args []string, stdout io.Writer) error`，啟動後在 stdout 輸出一行 `listening on <實際位址>`，測試以 `-listen 127.0.0.1:0` 取得實際連接埠。
- 收到 SIGINT 或 SIGTERM 時停止 gRPC 服務，再關閉引擎。狀態只在記憶體中，關閉即消失。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `go.mod`、`go.sum` | 新增 | 模組與 gRPC、protobuf 依賴 |
| `internal/decimal/` | 新增 | 20 位小數的精確數值 |
| `internal/matching/book.go` | 新增 | 價格優先、同價 FIFO |
| `internal/matching/engine.go` | 新增 | 多交易對與併發 |
| `api/matching/v1/` | 新增 | gRPC 介面 |
| `internal/server/` | 新增 | 檢查、轉換、回報佇列 |
| `cmd/matching/` | 新增 | 可啟動的服務 |

## 實作任務
### T01 — 精確定點數值
- Scenario IDs: AC014、AC016、AC017、AC018、AC019
- RED 準備：先建立 `go.mod`（`module tradematching`、`go 1.25.0`，此時沒有外部依賴）。它列在 `test_paths`，讓 RED 的失敗原因是缺少 `decimal` 的實作，而不是環境錯誤。
- RED：`TestDecimal` 以表格測試解析、輸出、比較與相減，含第 20 位差異、`1 - 0.00000000000000000001`、`0.3` 連減三次 `0.1`、38 位全為 9、`100.00` 等於 `100`，以及所有不合格式的輸入。因 `decimal` 尚未實作而失敗。
- GREEN：實作 `Decimal`。
- Dependencies: 無

### T02 — 單一委託簿撮合
- Scenario IDs: AC001～AC007、AC014～AC019
- RED：`TestBook` 直接對 `Book` 下單，斷言完整的事件序列（受理、成交編號、訂單 ID、價格、數量、剩餘）。因 `Book` 尚未實作而失敗。
- GREEN：價位排序、FIFO 串列、部分成交、剩餘掛單。
- Dependencies: T01

### T03 — 多交易對引擎
- Scenario IDs: AC008、AC011
- RED：`TestEngine` 以 `-race` 執行，涵蓋：
  - 不同交易對互不影響。
  - 8 個 goroutine 對同一交易對送出合計 10,000 張交叉訂單，檢查受理一次、ID 不重複、不超量、每個成交編號恰有買賣各一且價量相同。
  - 事件送到正確的 sink 且順序正確；引擎關閉後 `Submit` 回錯而不會卡住；`NewEngine` 拒絕無效的交易對清單。
- GREEN：`Engine`、`Sink`、批次處理。
- Dependencies: T02

### T04 — gRPC 下單與回報
- Scenario IDs: AC001～AC010、AC012、AC014～AC019
- RED 準備（這些檔案列在 `test_paths`，依序執行）：
  1. 在 `go.mod` 加入 `google.golang.org/grpc v1.81.1` 與 `google.golang.org/protobuf v1.36.11`，並撰寫 `matching.proto`。
  2. 用 X01 產生程式碼。
  3. 用 X02 整理依賴。必須在建立 `server_test.go` 之前執行，因為測試會引用尚未存在的 `internal/server`，會讓 `go mod tidy` 失敗。
- RED：`TestTrade` 以真實 TCP 連線（`127.0.0.1:0`）啟動 server，每個 Scenario 一個 subtest，Scenario Outline 的每一列各自驗證。因 server 尚未實作而失敗。
- GREEN：實作 server 與 session，完成後再執行一次 X02 確認依賴完整。
- Dependencies: T03

### T05 — 慢速串流保護與服務程式
- Scenario IDs: AC001、AC011、AC013
- RED：以 `-race` 執行三個測試：
  - `TestSlowStreamIsTerminated`：將 `MaxPendingReports` 設為小值，客戶端使用固定的 64 KB 接收視窗，只送不讀直到傳送失敗或送完足量訂單；同時另一條連線持續下單並在期限內收到受理與成交。之後讀取慢速串流到結束，狀態必須是 `ResourceExhausted`。因 T04 尚未實作上限而失敗。
  - `TestConcurrentStreams`：8 條 gRPC 串流合計 10,000 張交叉訂單，檢查項目與 T03 相同。
  - `TestRun`：以 `run` 啟動服務，經回報的位址成交一筆，未設定的交易對被拒絕，取消 context 後正常結束；缺少 `-symbols` 時回錯。
- GREEN：session 上限與溢出狀態、`cmd/matching`。
- Dependencies: T04

## 測試注意事項
- 斷言「沒有任何成交回報」時不得用 sleep。改在同一條串流、同一交易對再送一張不會成交的有效訂單，等到它的受理回報後，確認其間沒有成交回報。
- 不可用拒絕回報當作上述的同步點，因為它與其他回報不保證先後。
- 檢查「委託簿沒有新增任何掛單」時，之後送出對手方向的有效訂單，確認沒有成交。
- 所有等待都要有期限，逾時即失敗。

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001 | T02、T04、T05 | 單元、gRPC、程式 | `TestBook`、`TestTrade`、`TestRun` |
| AC002～AC007 | T02、T04 | 單元、gRPC | `TestBook`、`TestTrade` |
| AC008 | T03、T04 | 核心、gRPC | `TestEngine`、`TestTrade` |
| AC009、AC010、AC012 | T04 | gRPC | `TestTrade` |
| AC011 | T03、T05 | 核心、gRPC（皆含 race） | `TestEngine`、`TestConcurrentStreams` |
| AC013 | T05 | gRPC（含 race） | `TestSlowStreamIsTerminated` |
| AC014、AC016～AC019 | T01、T02、T04 | 單元、gRPC | `TestDecimal`、`TestBook`、`TestTrade` |
| AC015 | T02、T04 | 單元、gRPC | `TestBook`、`TestTrade` |

## Tasks manifest
見 tasks.json。相依順序為 T01 → T02 → T03 → T04 → T05，每個任務都直接使用前一個的介面。沒有 ADR，timeout 300 秒。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- 全新專案，沒有資料遷移；回復方式為還原 commit。
- `protoc-gen-go` 為 1.32.0，產生的程式碼可與較新的 protobuf runtime 搭配。`protoc-gen-go-grpc` 位於 gvm 的 Go 1.25.1 目錄，執行環境的 PATH 必須包含它，否則 X01 會失敗。
- 價位 slice 在遠離最佳價的位置插入時需要搬移元素。價位數量極多時會變慢，是否需要調整由 F261228900 的量測決定。
- 本機沒有的間接依賴會由 X02 下載，需要網路。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
