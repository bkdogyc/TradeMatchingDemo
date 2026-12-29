# F261229498 Verification Report

## 實作摘要
- `serve` 在串流 context 已結束時等接收端返回，取得 `Recv` 的拒絕原因；`Trade` 據此記「訊息超過大小上限」或「訊息無法解碼」並寫「串流中斷」Warn。
- 開啟觀測時以 `context.WithoutCancel` 呼叫 `ProcessTimed`，已排入的批次一定取得結果，指標不再漏記。
- F261229815-AC001 偶發失敗的判定：服務漏記，不是測試停得太早。`TestStopMetrics` 修正前穩定重現指令數、成交筆數與 queue、match、deliver、send 樣本缺漏。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229498-AC001 | T01 | Passed |
| F261229498-AC002 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 結束原因記為客戶端取消，且沒有串流中斷記錄 | exit 1 (406a7e74d01d) | exit 0 (48f8500b39bb) | - |
| T02 | done | 停止服務後指令數、成交筆數與部分階段樣本缺漏 | exit 1 (37d4f6ab40d5) | exit 0 (9a3c6637704c) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (fedef27c784a) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (1905f9d67512) |

### Scenario Conformance

| Scenario | Step | Code | Test | Result |
|---|---|---|---|---|
| F261229498-AC001 | Given 服務已啟動且一條串流已開啟 | internal/server/server.go:92 | internal/server/end_test.go:45 | pass |
| F261229498-AC001 | When 客戶端在該串流送出<訊息> | internal/server/server.go:173 | internal/server/end_test.go:163, internal/server/end_test.go:188 | pass |
| F261229498-AC001 | Then 客戶端收到狀態 <狀態> | internal/server/server.go:177 | internal/server/end_test.go:47 | pass |
| F261229498-AC001 | And stderr 有含該串流編號與「<原因>」的串流中斷 Warn 記錄 | internal/server/server.go:101, internal/server/server.go:187 | internal/server/end_test.go:57 | pass |
| F261229498-AC001 | And 該串流的結束記錄附上相同的原因 | internal/server/server.go:116, internal/server/server.go:165 | internal/server/end_test.go:54 | pass |
| F261229498-AC001 | Examples: 訊息=一則超過 4 MB 的訊息, 狀態=ResourceExhausted, 原因=訊息超過大小上限 | internal/server/server.go:190 | internal/server/end_test.go:40 | pass |
| F261229498-AC001 | Examples: 訊息=一則無法解碼的訊息, 狀態=Internal, 原因=訊息無法解碼 | internal/server/server.go:192 | internal/server/end_test.go:41 | pass |
| F261229498-AC002 | Given 服務開啟觀測，一張限價賣單已掛在委託簿 | internal/server/server.go:125 | internal/server/end_test.go:95, internal/server/end_test.go:115 | pass |
| F261229498-AC002 | And 撮合在送出回報給下單方之後、回報處理結果之前暫停 | internal/server/server.go:258 | internal/server/end_test.go:76 | pass |
| F261229498-AC002 | When 下單方送出可與它成交的買單，收到受理與成交回報 | internal/server/server.go:234 | internal/server/end_test.go:121 | pass |
| F261229498-AC002 | And 服務停止後撮合繼續 | internal/server/server.go:165 | internal/server/end_test.go:124, internal/server/end_test.go:131 | pass |
| F261229498-AC002 | Then 串流結束時指標已含限價指令數 1 與成交筆數 1 | internal/server/server.go:262 | internal/server/end_test.go:140 | pass |
| F261229498-AC002 | And validate、queue、match、deliver、send 各有一個耗時樣本 | internal/server/server.go:242 | internal/server/end_test.go:142 | pass |

<!-- bdd-tdd:evidence:end -->

## Code Review
沒有獨立審查。final 通過後做過逐步驟場景核對。

## 變更與偏差
- Changed files: `internal/server/server.go`、`internal/server/end_test.go`、`docs/features/F261229498/`
- Deviations: 無
- Tests changed after RED: 無

## 未解決事項與限制
- 原本偶發失敗的 `TestExport` 只隨 V02、V03 各執行一次並通過，沒有另外反覆執行；漏記的成因由 `TestStopMetrics` 重現與驗證。
- 因待送回報超過上限而中斷時，處理中批次的指標仍可能漏記（不在本次範圍）。
