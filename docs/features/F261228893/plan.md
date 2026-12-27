# [F261228893] Implementation Plan

## 目標與範圍
- BDD version: B2
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 前置功能 F261228277 已讓待送筆數準確，並以 `take` 逐批取出。

## 技術方案

### 為什麼要改撮合核心
固定張數的分段無法保證不超限：每張訂單可能各自掃過許多自己的掛單，1,000 張就可能產生數十萬筆回報。因此由引擎在處理途中依「已產生的回報數」停下，並告訴呼叫端處理了幾張。這樣唯一無法避免的就是單一訂單自己造成的大量回報，與規格的已知限制一致。

### `internal/matching/engine.go`
- 新增 `Process(ctx context.Context, symbol string, sink Sink, orders []Order, maxEvents int) (int, error)`：
  - 依序處理 `orders`，在每張訂單之前檢查，已交給 `sink` 的事件數達到 `maxEvents` 就停止。因此至少處理一張，超出量最多是最後一張訂單的事件數。
  - 等到處理結束才返回，回傳已處理的張數。返回前，該批事件都已呼叫 `Deliver`。
  - `ctx` 取消或引擎關閉時回錯。已排入佇列的部分可能仍會被處理。
  - 呼叫端依回傳的張數，把剩餘訂單再次送入。
- `submission` 增加事件上限與容量為 1 的完成通知 channel，兩種送入方式共用同一個 `run` 迴圈。引擎寫入通知時不得阻塞，呼叫端已放棄等待也一樣。
- `Submit` 的介面與行為不變，仍是非同步且不限事件數，供吞吐量驗證使用。

### `internal/server/session.go`
- 暫停門檻 `high = limit - limit/8`，保留 1/8 的額度給其他串流造成的成交，以及最後一張訂單的超出量。
- 新增 `wait(ctx) (room int, err error)`，只由接收 goroutine 呼叫：
  - 待送筆數（`len(pending) + sending`）小於 `high` 時，立即返回剩餘額度 `high - 待送筆數`。
  - 否則等待傳送端通知。`take` 發現上一批已送出（`sending > 0`）時，以不阻塞的方式通知，等待端收到後重新計時並再次檢查。
  - 連續 `stallTimeout` 沒有任何通知時，返回 `ResourceExhausted` 狀態錯誤。
  - `ctx` 取消時返回其錯誤。
  - `closed` 為真時一律返回 `ResourceExhausted` 錯誤。溢出會清空佇列，若不檢查，會誤判為有額度而繼續送單（BR-003）。
- 硬性上限的判斷不變（BR-006）。

### `internal/server/server.go`
- `Config` 新增 `StallTimeout time.Duration`，0 代表預設 10 秒。`cmd/matching` 使用預設值，不需修改。
- `submit` 的處理方式：
  - 每次送出拒絕回報之前先呼叫 `wait`。
  - 每個交易對的訂單重複「`wait` 取得額度 → `Process`，事件上限取額度與 4,096 的較小值 → 移除已處理的訂單」，直到處理完。
  - 4,096 是單次占用撮合 goroutine 的上限，讓其他串流的訂單有機會插入。
- `wait` 返回的狀態錯誤原樣回傳給 `Trade`；引擎錯誤仍轉為 `Unavailable`。
- 接收 goroutine 在暫停期間不呼叫 `Recv`，因此客戶端後續的訊息由 gRPC 流量控制擋住，不會累積在服務端。
- 同一則訊息的拒絕回報仍先於有效訂單處理，兩者之間本來就不保證先後。

### `api/matching/v1/matching.proto`
只在 `Trade` 的註解補充：客戶端必須一邊送出一邊讀取；待送回報接近上限時會暫停處理指令，連續 10 秒無法送出回報則以 `RESOURCE_EXHAUSTED` 中斷；中斷時一則訊息可能只處理了一部分。用 X01 重新產生程式碼。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/matching/engine.go` | 新增 `Process` | 依回報數停下並回報進度 |
| `internal/matching/process_test.go` | 新增 | 核心測試 |
| `internal/server/session.go` | 等待額度與停止讀取的判斷 | BR-001、BR-002 |
| `internal/server/server.go` | 分段送入引擎、`StallTimeout` | BR-001～BR-005 |
| `internal/server/pause_test.go` | 新增 | 驗收測試 |
| `internal/server/stream_test.go` | 設定較短的 `StallTimeout` | 既有慢速串流的中斷時機改變 |
| `api/matching/v1/` | 只有註解 | 說明對外行為 |

## 實作任務
### T01 — 引擎依回報數分段處理
- Scenario IDs: AC001、AC002、AC004
- RED：新增 `TestProcess`，因 `Engine.Process` 不存在而失敗。涵蓋：
  - 事件數達到上限後停止，回傳正確的張數；用剩餘訂單重複呼叫後，全部訂單依序受理與成交，結果與一次處理相同。
  - 單一訂單產生的事件超過上限時，仍完整處理該張訂單，只處理一張。
  - 只計算送單方 `sink` 的事件，屬於其他 `sink` 的掛單成交不計入。
  - 返回時該批事件都已送達各 `sink`。
  - 撤單也依序處理並計入事件數。
  - 未知的交易對、`ctx` 取消、引擎關閉都會回錯，不會卡住；呼叫端放棄等待後，引擎仍能處理後續訂單。
- GREEN：實作 `Process`。
- Dependencies: 無

### T02 — 依讀取速度暫停與中斷串流
- Scenario IDs: AC001～AC007
- RED 準備：`stream_test.go` 的 `TestSlowStreamIsTerminated` 只在 `server.Config` 加上 `StallTimeout: time.Second`，並更新相關註解，斷言不變。原因是慢速串流改為停止讀取一段時間後才中斷，而該測試的期限是 5 秒。
- RED：新增 `TestPause`，每個情境一個 subtest。因 `Config.StallTimeout` 不存在而失敗。除 AC001 外，待送回報上限都設為 10,000。
  - AC001：真實 TCP 連線、預設設定。一個 goroutine 持續讀取，同時以一則訊息送出 140,000 張訂單，價格與數量都是 `1`，使訊息小於 4 MB。核對受理與成交各 140,000 筆、每張訂單剩餘 0、賣單的成交編號依送出順序遞增，最後再下一張有效訂單。
  - AC002：100 則訊息，每則 500 張賣單接 500 張買單，邊送邊讀，核對全部受理與成交回報。
  - AC003：一則訊息送出 50,000 張未知交易對的訂單，邊送邊讀，核對每個對照編號恰好拒絕一次，之後的有效訂單仍被受理。
  - AC004：使用 `limit_test.go` 的假串流，`StallTimeout` 5 秒。送出 50,000 張不會成交的訂單，讓 `Send` 阻塞 500 毫秒後放行，核對收到全部受理回報且順序與送出相同。
  - AC005：假串流，`StallTimeout` 1 秒。送出 50,000 張訂單，每 40 毫秒放行一次 `Send`，總時間必須超過 1 秒，核對收到全部回報且 `Trade` 沒有返回。
  - AC006：真實 TCP 連線，`StallTimeout` 1 秒。慢速串流使用獨立連線與固定 64 KB 視窗，送出 50,000 張價格 1、數量 1 的買單，完全不讀取。
    - 等待期間，另一條串流持續以價格 100 自行成交，每筆都在期限內完成。
    - 慢速串流結束時，經過時間不少於 1 秒，狀態為 `ResourceExhausted`。
    - 之後由其他串流分批送出價格 1、數量 1,000 的賣單，每張讀完回報才送下一張，直到沒有成交，算出已受理的買單數 N。N 必須大於 0、小於 50,000，且不少於慢速串流讀到的受理回報數。不可用單一大單掃完，否則會觸發已知限制。
  - AC007：假串流，`StallTimeout` 1 分鐘。送出 50,000 張買單並讓 `Send` 阻塞，然後取消 context。`Trade` 必須在共用的 10 秒期限內返回；以直接對引擎下單的方式算出已受理的買單數，必須不超過 10,000，且後續訂單照常受理與成交。
  - 額外案例（FR-001）：同一條串流先掛出 20,000 張數量 1 的賣單並讀完受理回報，再以一則訊息送出 200 張數量 100 的買單，邊送邊讀，必須收到全部回報而不中斷。用來防止改回固定張數的分段。
  - 除 AC004、AC005 刻意安排的間隔外，不使用固定等待。大量傳輸的情境使用 60 秒期限。
- GREEN：依技術方案修改 `session.go`、`server.go` 與 proto 註解，並執行 X01。
- Dependencies: T01

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001、AC002 | T01、T02 | 核心、gRPC（含 race） | `TestProcess`、`TestPause` |
| AC003、AC006 | T02 | gRPC（含 race） | `TestPause` |
| AC004 | T01、T02 | 核心、`Server.Trade` 加假串流 | `TestProcess`、`TestPause` |
| AC005、AC007 | T02 | `Server.Trade` 加假串流 | `TestPause` |

## Tasks manifest
見 tasks.json。T02 直接使用 T01 的 `Process`，所以依序執行。沒有 ADR，timeout 300 秒。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`（含吞吐量驗證）
- V03 `go test -race -count=1 ./internal/...`

## 風險、遷移與回復
- 每條串流一次只有一段訂單在引擎中，處理完才送下一段。單一串流經 gRPC 的吞吐量可能下降，但本專案沒有 gRPC 吞吐量標準，撮合核心的標準由 V02 驗證。
- 一則訊息含多個交易對時，改為逐一處理，不再同時排入各交易對的佇列。結果與順序保證不變。
- 只送不讀、待送回報達到上限 7/8 的客戶端，會停在暫停狀態並於 10 秒後中斷。先送完全部訂單才開始讀取的客戶端需改為邊送邊讀，已寫入 proto 註解。
- 其他串流的訂單在短時間內大量成交同一條串流的掛單時，仍可能超過上限而中斷，屬於核准的限制（BR-006）。
- 沒有資料遷移；回復方式為還原 commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
