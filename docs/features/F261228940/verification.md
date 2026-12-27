# F261228940 Verification Report

## 實作摘要
- 核心：新增 `TypeMarket`，沿用同一段撮合迴圈，不比較價格；剩餘數量以 `Canceled` 回報，不掛入委託簿。
- gRPC：`NewOrder` 新增 `type`，未指定視為限價單；新增拒絕原因 `INVALID_ORDER_TYPE`。只新增內容，不更動既有編號。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B3 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228940-AC001 | T01, T02 | Passed |
| F261228940-AC002 | T01, T02 | Passed |
| F261228940-AC003 | T01, T02 | Passed |
| F261228940-AC004 | T01, T02 | Passed |
| F261228940-AC005 | T02 | Passed |
| F261228940-AC006 | T01, T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 市價單尚未實作：被當成價格 0 的限價單掛入委託簿或成交後沒有取消回報 | exit 1 (91ca6ece4a5b) | exit 0 (438e927755ac) | - |
| T02 | done | server 尚未處理訂單類型，市價單因沒有價格被回價格無效 | exit 1 (ea74654e3e39) | exit 0 (04b9896b688a) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (fd107ad50e65) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (32e788edbb48) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T02 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching.pb.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過 production code 與新增的測試，沒有發現需要修正的缺陷。既有測試檔沒有修改且全部通過，核心吞吐量測試仍達標。獨立審查在交付後另行執行。

## 變更與偏差
- Commits：T01 `113da18`、T02 `26d14cb`。
- Changed files: `internal/matching/`（`book.go`、`market_test.go`）、`api/matching/v1/`、`internal/server/`（`server.go`、`market_test.go`）。
- Deviations: 無
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 市價單沒有滑價保護，會依序吃到對手方較差的價位，屬核准的範圍限制。
- 吞吐量測試的負載只含限價單，因此沒有量測市價單本身的速度。
