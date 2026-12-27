# F261228900 Verification Report

## 實作摘要
- 新增 `test/perf/throughput_test.go`，經公開介面直接驅動 gRPC 服務所用的 `matching.Engine`，沒有修改 production code。
- `TestThroughput`：8 個交易對、每側 1,000 個深度價位，暖機 1 秒後量測 5 秒，低於每秒 1,000,000 筆即失敗。
- `TestLoadCorrectness`：約 400,000 張訂單，逐筆核對受理、成交、FIFO 與精確到小數第 20 位的總量。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B3 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228900-AC001 | T01 | Passed |
| F261228900-AC002 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | - | - | exit 0 (95b24c9a6f3f) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (7cc0fc1bc3c9) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (5963f57c5344) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過測試：每筆成交來自兩張獨立限價單，只以買方事件計一次，量測後核對受理與成交總數，門檻與量測時間符合核准內容，也沒有跳過機制。獨立審查在交付後另行執行。

## 變更與偏差
- Commit：T01 `67a137e`。
- Changed files: `test/perf/throughput_test.go`。
- Deviations: 無。核心行為已在 F261228962 完成，因此以 `existing` 任務驗證，沒有 RED，也不需要調校核心。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 測試通過代表實測值不低於每秒 1,000,000 筆。實際數字只在 `-v` 模式顯示，核准指令不含 `-v`，因此本報告沒有記錄。可執行 `go test -count=1 -v ./test/perf -run TestThroughput` 查看。
- 結果只代表執行測試的這台開發機，且不包含 gRPC 的負擔。
