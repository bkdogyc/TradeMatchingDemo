# F261228972 Verification Report

## 實作摘要
- 核心：`Order` 新增 `Type` 與 `Target`，`Book` 以訂單 ID 索引現存掛單，可移除任一順位並清除空價位。
- gRPC：`Command` 新增 `cancel_order`，回報新增 `Canceled`，拒絕原因新增 `ORDER_NOT_FOUND`。只新增內容，不更動既有編號。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B3 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228972-AC001 | T01, T02 | Passed |
| F261228972-AC002 | T01, T02 | Passed |
| F261228972-AC003 | T01, T02 | Passed |
| F261228972-AC004 | T01, T02 | Passed |
| F261228972-AC005 | T02 | Passed |
| F261228972-AC006 | T01, T02 | Passed |
| F261228972-AC007 | T01, T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | Canceled、CancelRejected、TypeCancel、Order.Target、Book.Cancel 與 Book.orders 尚未實作 | exit 1 (b33aab9a41cb) | exit 0 (8ab3e8456df7) | - |
| T02 | done | server 尚未處理 cancel_order，撤單指令以方向無效被拒絕 | exit 1 (aa02c84508d4) | exit 0 (c4c2ce484eb2) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (36fd64730881) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (6096490467f6) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T02 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching.pb.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過 production code 與新增的測試，沒有發現需要修正的缺陷。既有測試檔沒有修改且全部通過，核心吞吐量測試在加入索引後仍達標。獨立審查在交付後另行執行。

## 變更與偏差
- Commits：T01 `9fd06db`、T02 `bd74d07`。
- Changed files: `internal/matching/`（`book.go`、`engine.go`、`cancel_test.go`）、`api/matching/v1/`、`internal/server/`（`server.go`、`session.go`、`cancel_test.go`）。
- Deviations: 無
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 依核准規則，撤單不檢查身分，且原下單的串流不會收到其他串流撤單的通知。
- 吞吐量測試的負載不含撤單指令，因此沒有量測撤單本身的速度。
