# [F261229890] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無，設計寫在本檔

## 技術方案
### 撮合核心（T01）
- 新增 `Result{Processed, Trades int; Enqueued, Started, Matched, Delivered time.Time}` 與 `ProcessTimed(ctx, symbol, sink, orders, maxEvents) (Result, error)`。`Process`、`Submit` 的簽章與行為不變。
- `submission` 只多一個 `result *Result`。非 nil 時，撮合 goroutine 在取出、撮合完、`flush` 完各取一次時間，並以 `book.trades` 前後相減取得成交筆數，寫入後才送出 `done`。`Enqueued` 由呼叫端在排入前取得。
- `Process` 與 `ProcessTimed` 共用內部實作；`done` 維持 `chan int`，未計時的呼叫不增加配置，每批只多 nil 判斷。
- ctx 取消或引擎關閉時回傳零值 `Result`，不讀取可能仍在寫入的內容。

### server 層（T02）
新增 `internal/server/observe.go`，`Config` 新增 `Observe *ObserveConfig`（`SlowRequest time.Duration`，0 代表預設 100ms）。nil 即關閉：session 不持有觀測物件，server 走原本的 `Process`，不取時間也不累計。

**一則請求的狀態**：開始時間、指令數、拒絕數、成交筆數、已知交易對清單、六個階段的累計耗時、完成門檻。狀態與下列累計值都由 `session.mu` 保護；接收端先在區域變數算好耗時，每段只上鎖寫入一次。

- `validate`：收到訊息到分組完成，扣除期間的等待。
- `backpressure`：`session.wait` 第一次需要等待時記下起點，返回時累加；沒有等待就不取時間。
- `queue`、`match`、`deliver`：由 `Result` 的時間戳記相減，各段加總。
- `send`：請求全部交給核心處理完，到回報都已寫入串流。
- 拒絕數為格式檢查拒絕的筆數，加上撤單找不到訂單的筆數。後者在觀測開啟時由 `Deliver` 累計：`CancelRejected` 只會送給提出撤單的串流，且 `ProcessTimed` 返回時已送達，所以取前後差即屬於該請求。

**完成的判定**：session 累計「已排入」與「已送出」的回報數。請求處理完時登記當下的已排入數；若已全部送出就立即完成，否則排入等待清單。`take()` 確認上一批送出後，取出所有已達標的請求。

**中斷的收尾**：`session.close()` 取出處理中與等待中的所有請求，標示未完成，時間算到此刻；若正在等待額度，把進行中的等待計入 `backpressure`，若已在等待傳送則計入 `send`。之後接收端對該請求的更新一律忽略。`close` 在「串流結束」記錄之前執行，因此不需等待接收端的 goroutine。溢出後佇列已清空，但請求仍由 `close` 收尾，不可因 `closed` 已為 true 而略過。

**記錄**（一律在釋放 `mu` 後寫）
- Debug「請求完成」：`symbols`、`commands`、`rejected`、`trades`、`total`、六個階段、`slowest_phase`；未完成時加 `incomplete=true`。先以 `Enabled` 判斷，未啟用就不組屬性。
- Warn「慢請求」：總時間達到門檻時寫，屬性同上並加 `suppressed`。每條串流每秒最多一行，節流狀態由 `mu` 保護。
- 未知交易對的名稱不放入 `symbols`。

所有觀測用的時間都經由 `observe.go` 的套件變數 `observeNow`，讓測試能確認關閉時完全沒有呼叫。

順帶修正 `session.go` 中 `mu` 欄位的 gofmt 對齊（F261229420 遺留）。所有修改過的檔案都要符合 gofmt。

### 進入點（T03）
- 新增 `-observe`（預設 `false`）與 `-slow-request`（預設 `100ms`）。不論是否開啟觀測，`-slow-request` 不大於 0 都在監聽前回錯。
- 開啟時才設定 `Config.Observe`。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/matching/engine.go` | `Result`、`ProcessTimed` | FR-001 |
| `internal/server/observe.go` | 請求狀態、階段耗時、記錄與節流 | FR-001～FR-003 |
| `internal/server/server.go` | 設定、收集各段耗時 | FR-001、FR-004 |
| `internal/server/session.go` | 累計已排入與已送出、等待時間、收尾 | FR-001、BR-004 |
| `cmd/matching/main.go` | 兩個參數 | FR-001、FR-003、BR-005 |

## 實作任務
### T01 — 核心回傳各階段的時間
- Scenario IDs: F261229890-AC001
- RED：`TestProcessTimed` 斷言四個時間依序不遞減、張數與成交筆數正確（含撤單、分段、ctx 取消），且事件與 `Process` 相同。目前沒有 `ProcessTimed`。
- GREEN：修改 `engine.go`。
- Dependencies: 無

### T02 — 各階段耗時、慢請求與中斷時的記錄
- Scenario IDs: F261229890-AC001～AC006、AC008
- RED：
  - `observe_test.go` 的 `TestObserve` 沿用 `log_test.go` 的 `logRecorder` 與假串流。Debug 層級需要另建 logger。目前沒有 `Config.Observe`。
  - AC001 另驗證撤銷不存在的訂單計入拒絕數、同一則請求跨兩個交易對時各階段加總。
  - AC003 以假串流擋住 Send 至少 500 毫秒；`slowest_phase` 必須等於記錄中耗時最長的階段。
  - AC005 涵蓋停止讀取期限到期與待送回報溢出兩種中斷，並確認每則請求只有一筆記錄，且早於「串流結束」。
  - AC006 對兩個服務送出相同指令並比對全部回報。`observe_off_test.go`（package `server`）以計數函式替換 `observeNow`，確認關閉時呼叫 0 次、開啟時大於 0。
- GREEN：新增 `observe.go`，修改 `server.go`、`session.go`。
- Dependencies: T01

### T03 — 以參數開啟觀測並設定慢請求門檻
- Scenario IDs: F261229890-AC001、AC002、AC006、AC007
- RED：`cmd/matching/observe_test.go` 的 `TestObserveFlags` 經由 `run` 啟動並檢查 stderr，沿用 `log_test.go` 的 helper。目前沒有這兩個參數。AC006 在此確認未加 `-observe` 時，即使 `-log-level debug -slow-request 1ns` 也沒有逐請求與慢請求的記錄。
- GREEN：修改 `main.go`。
- Dependencies: T02

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229890-AC001 | T01、T02、T03 | 核心、gRPC、服務程式 | `TestProcessTimed`、`TestObserve`、`TestObserveFlags`（完整驗證） |
| F261229890-AC002 | T02、T03 | gRPC、服務程式 | `TestObserve`、`TestObserveFlags`（完整驗證） |
| F261229890-AC003 | T02 | 串流 | `TestObserve` |
| F261229890-AC004 | T02 | gRPC | `TestObserve` |
| F261229890-AC005 | T02 | 串流 | `TestObserve` |
| F261229890-AC006 | T02、T03 | gRPC、服務程式 | `TestObserve`、`TestObserveOff`（完整驗證）、`TestObserveFlags` |
| F261229890-AC007 | T03 | 服務程式 | `TestObserveFlags` |
| F261229890-AC008 | T02 | gRPC | `TestObserve` |

測試名稱或其註解須包含完整的 Scenario ID。

## Tasks manifest
見 tasks.json：T01～T03 依序執行，無 ADR，不使用 tools，timeout 540 秒。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`（含核心的吞吐量與配置測試）
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 其他串流造成的回報若早於請求完成就排入，會一併計入 `send` 的門檻，使 `send` 偏長；這是單一傳送佇列的實際等待時間。
- 請求在核心內處理到一半時串流中斷，該段的 `queue`、`match`、`deliver` 不計入，總時間仍正確。
- 開啟觀測會增加每則請求的配置與上鎖次數，實測在 F261229847。
- 併發風險集中在完成與中斷同時發生；請求一律在 `mu` 內取出，確保只完成一次，並以 race 測試驗證。
- 沒有資料遷移；還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
