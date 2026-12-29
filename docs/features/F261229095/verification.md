# F261229095 Verification Report

## 實作摘要
- `Server` 新增 `Drain`（停止受理）；`NotifyStop` 改為另外標記即將強制中斷，只有之後因 context 結束的串流才記為「服務停止」。
- `main` 停止時呼叫 `Drain`，強制中斷前才呼叫 `NotifyStop`。
- Commit：`ba53b43`（T01）。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229095-AC001 | T01 | Passed |
| F261229095-AC002 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 停止期間客戶端取消或逾時的串流仍記為「服務停止」 | exit 1 (29d750896c2f) | exit 0 (1871fea051b5) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (02b796a6b449) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (04bab6fe2a36) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已檢視完整差異，沒有發現需要修正的問題；獨立審查在交付後進行，結果見 controller status。

V03 第一次執行失敗，重跑後通過。失敗的是既有的 `TestServerMetrics/F261229815-AC001`：`matching.phase.duration` 缺少 `queue` 與 `deliver` 樣本。依程式碼分析是既有測試的競態：`observer.record` 先記請求總時間，再記各階段耗時，而測試的 `awaitRequests` 一看到請求總時間就採用同一次讀取的結果，讀取落在兩者之間時就會缺少樣本。兩處程式都不在本次變更內。沒有另外在修改前的版本重現。

## 變更與偏差
- Changed files: `internal/server/server.go`、`cmd/matching/main.go`、`cmd/matching/reason_test.go`
- Deviations: Plan 沒有列出 `expired`。期限到時 grpc-go 另有計時器取消串流，搶先時 context 的錯誤是取消而非逾時，所以停止期間另外比對期限是否已過。非停止期間的分類依 Out of scope 不變。
- Tests changed after RED: 無

## 未解決事項與限制
- 客戶端到期時送出的取消若早於服務端自己的期限到達，仍會記為「客戶端取消」。AC001 的逾時案例以擋住客戶端寫入排除這個競爭。
- 非停止期間也有相同的計時器競爭，逾時可能被記為「客戶端取消」，不在本次範圍。
- 既有的 `TestServerMetrics/F261229815-AC001` 會偶發失敗（見 Code Review），待另行修正。
