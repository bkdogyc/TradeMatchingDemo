# F261229890 Verification Report

## 實作摘要
- `internal/matching/engine.go`：新增 `Result` 與 `ProcessTimed`，每批取四個時間並計算成交筆數。`Process`、`Submit` 不取時間，行為不變。
- `internal/server/observe.go`：新增請求狀態、六個階段的累計、完成與中斷的判定、請求記錄與慢請求記錄的節流。
- `internal/server/server.go`、`session.go`：新增 `Config.Observe`；開啟時累計已排入與已送出的回報數，關閉時只多 nil 判斷。
- `cmd/matching/main.go`：新增 `-observe`（預設關閉）與 `-slow-request`（預設 100ms）。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: internal/server/observe_test.go

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229890-AC001 | T01, T02, T03 | Passed |
| F261229890-AC002 | T02, T03 | Passed |
| F261229890-AC003 | T02 | Passed |
| F261229890-AC004 | T02 | Passed |
| F261229890-AC005 | T02 | Passed |
| F261229890-AC006 | T02, T03 | Passed |
| F261229890-AC007 | T03 | Passed |
| F261229890-AC008 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 撮合核心尚無 ProcessTimed 與 Result，無法取得各階段時間與成交筆數 | exit 1 (48d0eb445543) | exit 0 (ea4411fd29b3) | - |
| T02 | done | server 尚無 Config.Observe、ObserveConfig 與 observeNow，沒有逐請求與慢請求記錄 | exit 1 (9550a929a64a) | exit 0 (4dc1814b12d9) | - |
| T03 | done | cmd/matching 尚無 -observe 與 -slow-request 參數 | exit 1 (72e0b385bc64) | exit 0 (4a5bc1b18b70) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (07517d491c08) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (b7451211e3a2) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現阻斷問題。已確認請求一律在持有 `session.mu` 時取出，所以完成與中斷同時發生時只會記錄一次；記錄都在釋放鎖之後才寫；ctx 取消時不讀取核心可能仍在寫入的 `Result`。獨立審查在交付後另行執行。

非阻斷問題：
- 傳送端剛取出已完成的請求、還沒寫記錄時服務停止，該筆記錄可能遺失或晚於「串流結束」。F261229815 會讓串流結束前等待進行中的寫入。
- 結構欄位的 gofmt 對齊已在第一輪修正中人工調整（`80dbe0f`），但沒有實際執行 gofmt 確認。

獨立審查（`8edfc40`、`2dab7e2`）的阻斷問題，已在第二輪修正：
- P1 `unbounded-unsent-requests`（`internal/server/observe.go` 的 `handled`）：開啟觀測時，客戶端停止讀取後持續送出不含指令的請求，等待清單會無限成長，且不受待送回報上限限制，可能耗盡記憶體。
- 第一輪修正 `80dbe0f` 只調整了格式，沒有處理這項問題。
- 第二輪修正 `fb6a6a5`：不含指令的請求在 `handled` 立即完成，不進入等待清單。回歸測試「不含指令的請求不等待傳送」擋住 Send 後連送 100 則空請求，確認記錄立即寫出。測試沿用歷史 RED，沒有另外記錄修正前的失敗。
- P2 `completed-request-log-lost-on-shutdown` 未修正，即上方第一項非阻斷問題。

## 變更與偏差
- Commits：T01 `df70ee7`、T02 `1fbf335`（格式修正 `80dbe0f`、P1 修正 `fb6a6a5`）、T03 `be91ad1`。
- Changed files: `internal/matching/engine.go`、`internal/matching/timed_test.go`、`internal/server/observe.go`、`internal/server/server.go`、`internal/server/session.go`、`internal/server/observe_test.go`、`internal/server/observe_off_test.go`、`cmd/matching/main.go`、`cmd/matching/observe_test.go`。
- Deviations: 計畫要求修改過的檔案都符合 gofmt，只有人工檢查，沒有執行 gofmt。
- Tests changed after RED:
  - `internal/server/observe_test.go`：移除與既有 helper 重複的 `cancelCommand`；溢出情境的賣單由 5,000 張改為 6,000 張。原本受理 5,000 筆加成交最多 5,000 筆，剛好等於上限而不會溢出，屬於測試資料錯誤。斷言不變。第二輪審查修正另新增空請求的回歸測試，沒有更動既有斷言。
  - `cmd/matching/observe_test.go`：停止服務前先等待預期的記錄出現；預期沒有記錄時改為等待 50 毫秒。原因是請求記錄在回報送出後才寫，停止服務不會等它。對記錄內容與行數的斷言不變。

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。沒有執行 `gofmt -l .`，因為它不在核准的指令內。
- 開啟觀測對 gRPC 路徑的效能影響尚未量測，屬於 F261229847。核心的吞吐量與配置測試已通過。
- 其他串流造成的回報若早於請求完成就排入，會使 `send` 偏長。
- 串流中斷時，仍在核心處理的那一段不計入 `queue`、`match`、`deliver`，總時間仍正確。
