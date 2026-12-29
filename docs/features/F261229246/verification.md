# F261229246 Verification Report

## 實作摘要
- 新增 `-shutdown-timeout`，預設 `10s`，不大於 0 或無法解析時不啟動。
- 等待期間再收到 SIGINT 或 SIGTERM 時，與逾期走同一段程式強制中斷。
- README 更新參數表與停止流程。
- Commit：`cd5ea05`（T01）。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229246-AC001 | T01 | Passed |
| F261229246-AC002 | T01 | Passed |
| F261229246-AC003 | T01 | Passed |
| F261229246-AC004 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | -shutdown-timeout 尚未定義，服務無法以該參數啟動，README 也沒有該參數 | exit 1 (58bfcca2729b) | exit 0 (73e97081fd8d) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (3cd66989d83e) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (d37a07c50cdb) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已檢視完整差異，沒有發現需要修正的問題；獨立審查在交付後進行，結果見 controller status。V01、V02、V03 通過。

## 變更與偏差
- Changed files: `cmd/matching/main.go`、`cmd/matching/shutdown_test.go`、`README.md`
- Deviations: Plan 預定以 `TestMain` 讓測試執行檔改為執行服務，但套件已有 `TestMain`，改用測試檔的 `init` 分流。驗證方式不變，仍是對真實行程送出訊號。
- Tests changed after RED: 無

## 未解決事項與限制
- 第二次訊號若在第一次訊號之後、登記完成之前的極短空檔到達會被忽略，需再送一次。
- 有只連線不送資料的客戶端時，期限短於 5 秒或第二次訊號的強制中斷可能延後到連線交握逾時（最長 5 秒）。沒有專屬測試。
- BR-004（第二次訊號不略過觀測資料的送出）沒有專屬測試，由程式流程保證。
- `matching.proto` 的註解仍寫「超過 10 秒」，即預設期限；該檔不在本小功能的授權路徑內。
- `CLAUDE.md` 的停止方式說明待更新，不在授權路徑內。
