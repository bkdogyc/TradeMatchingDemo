# [F261229420] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature
- Design / ADR: 無，設計寫在本檔

## 技術方案
使用標準函式庫 `log/slog` 的文字格式，不新增相依套件。

### server 層（T01）
- `Config` 新增 `Logger *slog.Logger`，nil 時使用 `slog.DiscardHandler`，既有呼叫端不受影響。
- `Server` 以 atomic 計數配置串流編號。`Trade` 建立帶有 `stream` 屬性的 logger，該串流的所有記錄都用它。
- `Trade` 開始時寫 Info「串流開始」（`stream`、`peer`）；返回前寫 Info「串流結束」（`stream`、`peer`、`duration`、`requests`、`reason`）。來源取自 `peer.FromContext`，取不到時為 `unknown`。
- 請求數在 `receive` 收到訊息時以 atomic 累計，因為 `Trade` 不等待兩個 goroutine 結束。
- 結束原因：
  - 串流的 context 已結束時一律由 context 判斷，不論 `select` 先選到哪個分支：服務正在停止為「服務停止」，逾時為「逾時」，其餘為「客戶端取消」。
  - 其他情況取 status 的訊息，因此中斷原因與客戶端收到的文字相同（「客戶端停止讀取回報」、「待送回報超過上限」）。
- 以 `RESOURCE_EXHAUSTED` 結束時，在結束記錄之前多寫一行 Warn「串流中斷」（`stream`、`reason`）。
- 新增 `Server.NotifyStop()`，由 `main` 在停止 gRPC 前呼叫，用來區分服務停止與客戶端取消。
- `session.wait` 每次呼叫第一次因額度不足而等待時，視為一次暫停並寫 Warn「暫停處理指令」（`stream`、`suppressed`）。距離上一行未滿 1 秒時只累計略過筆數。節流狀態只由接收端的 goroutine 使用，不需加鎖；寫記錄時不持有 `mu`。

### 進入點（T02）
- `run` 新增 `stderr io.Writer` 參數；`flag` 的輸出也導向它。
- 新增 `-log-level`，只接受 `debug`、`info`、`warn`、`error`；其他值在建立引擎與監聽之前回錯。
- 寫出 `listening on ...` 後記錄「服務啟動」（監聽位址、交易對）；結束時依序呼叫 `NotifyStop`、`grpcServer.Stop`、記錄「服務停止」，再關閉引擎。
- `grpc.NewServer` 加上 `grpc.WaitForHandlers(true)`，讓 `Stop` 等到各串流的結束記錄寫完。`Trade` 在 context 取消後立即返回，不會卡住停止流程。
- 本小功能不建立 `internal/telemetry`；README 的參數說明在 F261229490 一併撰寫。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/server/server.go` | `Config.Logger`、串流編號、開始／結束／中斷記錄、`NotifyStop` | FR-001、FR-002 |
| `internal/server/session.go` | 暫停記錄與節流 | FR-002、BR-002 |
| `cmd/matching/main.go` | `-log-level`、stderr、啟停記錄、等待 handler | FR-001、FR-003、FR-004 |

## 實作任務
### T01 — 串流的開始、結束、暫停與中斷記錄
- Scenario IDs: F261229420-AC002、AC003、AC004
- RED：`internal/server/log_test.go` 的 `TestStreamLog` 以 `Config.Logger` 收集記錄並逐項斷言。目前沒有 `Logger` 欄位與任何記錄，因此失敗。
  - AC003 用 `fakeStream` 送出 50,000 張訂單，1 秒內放行多次 Send 造成多次暫停，再等滿 1 秒後放行一次。斷言前段只有一行、下一行的 `suppressed` 大於 0。
  - AC004 兩種原因分別由停止讀取滿 `StallTimeout`，以及其他串流成交使待送回報超過上限觸發。斷言 Warn 與結束記錄的編號、原因相同。
  - 記錄收集器須可併發讀寫；假串流的建立邏輯抽成共用 helper，讓 `limit_test.go`、`pause_test.go` 與新測試共用，既有斷言不變。
- GREEN：依上述方案修改 `server.go`、`session.go`。
- Dependencies: 無

### T02 — 服務啟停記錄與層級參數
- Scenario IDs: F261229420-AC001、AC002、AC005、AC006、AC007
- RED：`cmd/matching/log_test.go` 的 `TestLog` 經由 `run` 啟動服務並檢查 stdout 與 stderr。目前 `run` 沒有 `stderr` 參數，也沒有 `-log-level`。`main_test.go` 的兩處 `run` 呼叫同步加上參數。
  - AC002 兩種結束方式都經由 `run` 驗證；服務停止時，串流結束的記錄必須早於服務停止的記錄。
  - AC005 使用預設的上限與 10 秒停止讀取期限，慢速客戶端以固定的小接收視窗連線；四個層級以 `t.Parallel` 同時執行。
- GREEN：依上述方案修改 `main.go`。
- Dependencies: T01（需要 `Config.Logger` 與 `NotifyStop`）

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| F261229420-AC001 | T02 | 服務程式 | `TestLog` |
| F261229420-AC002 | T01、T02 | gRPC、服務程式 | `TestStreamLog`、`TestLog`（完整驗證） |
| F261229420-AC003 | T01 | 串流 | `TestStreamLog` |
| F261229420-AC004 | T01 | 串流 | `TestStreamLog` |
| F261229420-AC005 | T02 | 服務程式 | `TestLog` |
| F261229420-AC006 | T02 | 服務程式 | `TestLog` |
| F261229420-AC007 | T02 | 服務程式 | `TestLog` |

測試名稱或其註解須包含完整的 Scenario ID。

## Tasks manifest
見 tasks.json：T01、T02 兩個任務，無 ADR，不使用 tools，timeout 540 秒。

## 驗證命令
- `go vet ./...`
- `go test -count=1 -p 1 ./...`
- `go test -race -count=1 ./internal/... ./cmd/...`

## 風險、遷移與回復
- 記錄寫到 stderr 可能阻塞（例如管線沒有人讀取），只影響該串流的處理，不影響撮合 goroutine，因為 `Deliver` 內不寫記錄。
- AC005 需等待預設的 10 秒停止讀取期限，會使 `cmd/matching` 的測試多花十多秒。
- `WaitForHandlers` 使 `Stop` 等待 handler 返回；既有的「串流開著時取消仍會結束」測試會驗證不卡住。
- 沒有資料遷移；還原 commit 即可回復。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
