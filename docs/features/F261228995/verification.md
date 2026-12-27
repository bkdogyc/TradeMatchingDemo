# F261228995 Verification Report

## 實作摘要
- `internal/server/server.go`：指令因未知的交易對被拒絕，且名稱超過 64 位元組時，在放進待送回報之前就把名稱換成空字串。下單與撤單共用同一處檢查。
- `api/matching/v1/matching.proto`：只在 `Report.symbol` 加上註解，欄位與編號不變。
- `internal/server/symbol_test.go`：新增 `TestLongSymbol`，以真實 TCP 連線驗證四個情境。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B2 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228995-AC001 | T01 | Passed |
| F261228995-AC002 | T01 | Passed |
| F261228995-AC003 | T01 | Passed |
| F261228995-AC004 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 超過 64 位元組的未知名稱仍原樣附在拒絕回報中，且記憶體隨名稱長度成長 | exit 1 (fc61de723b44) | exit 0 (38c2bd383211) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (541603636df9) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (634fc95ca070) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T01 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching.pb.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部程式與測試差異，沒有發現需要修正的缺陷。判斷依據是拒絕原因加上長度，因此啟動時設定的長名稱交易對因其他原因被拒絕時，仍附上完整名稱，測試也涵蓋這一點。獨立審查在交付後另行執行。

## 變更與偏差
- Commit：T01 `3986b70`。
- Changed files: `internal/server/server.go`、`internal/server/server_test.go`、`internal/server/symbol_test.go`、`api/matching/v1/matching.proto`、`api/matching/v1/matching.pb.go`。
- Deviations: 無。`server_test.go` 只讓 `start` 可加入額外的交易對，既有測試內容不變。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 補充 F261228962 報告的「數十 MB」：該說法在本次修正前不成立，因為未知名稱沒有長度上限。修正後每筆待送回報的大小有上限，預設 262,144 筆估計約占用 50 MB。這是推算值，沒有實測。
- 上述估計只計上限內的筆數。目前實際累積量仍可能接近上限的 2 倍，由 F261228277 修正。
- 惡意客戶端同時開啟大量串流，或持續掛入不成交的訂單，仍可能耗盡記憶體，屬於核准的範圍限制。
