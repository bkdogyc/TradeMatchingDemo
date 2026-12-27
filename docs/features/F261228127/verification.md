# F261228127 Verification Report

## 實作摘要
- gRPC 的價格、數量、剩餘數量與取消數量改為 int64，單位為 0.00000001。新欄位使用新編號，舊編號已保留，因此舊格式的訂單會被拒絕。
- 撮合核心直接以 int64 比較與相減，不做乘法或加總。
- `matching.proto` 的註解寫明單位、有效範圍與金額溢位提醒。
- 刪除不再使用的 `internal/decimal`。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B2 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261228127-AC001 | T01 | Passed |
| F261228127-AC002 | T01 | Passed |
| F261228127-AC003 | T01 | Passed |
| F261228127-AC004 | T01 | Passed |
| F261228127-AC005 | T01 | Passed |
| F261228127-AC006 | T01 | Passed |
| F261228127-AC007 | T01 | Passed |
| F261228127-AC008 | T01 | Passed |
| F261228127-AC009 | T01 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | 價格與數量仍是字串與 decimal.Decimal，以 int64 呼叫的測試編譯失敗 | exit 1 (a48a67ccf700) | exit 0 (cf80c0dbcf7a) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (fdf27212e7b9) |
| V03 | go test -race -count=1 ./internal/... | Passed | exit 0 (3481f43ec016) |

### Tool Runs

| Task | Tool | Result (log sha) | Changed files |
|---|---|---|---|
| T01 | X01 | exit 0 (e3b0c44298fc) | api/matching/v1/matching.pb.go |
| T01 | X02 | exit 0 (e3b0c44298fc) | internal/decimal/decimal.go, internal/decimal/decimal_test.go |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過 production code、吞吐量測試與兩個新測試檔的完整內容；既有核心與服務測試則核對案例名稱、常數、門檻與斷言的變動，沒有發現需要修正的問題。FR-006 的註解已人工確認。獨立審查在交付後另行執行。

## 變更與偏差
- Commit：T01 `ef93926`。
- Changed files: `api/matching/v1/`、`internal/matching/`、`internal/server/`、`internal/decimal/`（刪除）、`cmd/matching/main_test.go`、`test/perf/throughput_test.go`。
- Deviations: 無。
- 既有測試移除的案例只有字串格式專屬的項目：寫法不同但數值相同、`1e5`、`abc`、位數過多；以及依 BR-004 改為有效的「市價單帶有價格 0」。
- 原本使用價格 `"1"` 的大量下單測試改用 2，避免與價格為 1 的標記訂單成交；筆數、門檻與期限不變。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有未執行或失敗的核准測試。
- 這是不相容的介面變更，服務與所有客戶端必須同時更新。
- 客戶端若以 int64 直接計算價格 × 數量會溢位，服務無法防止，只在 proto 註解提醒。
- 本功能只縮小資料，核心的配置次數由 F261228221 處理。
- 吞吐量測試通過代表不低於每秒 1,000,000 筆；核准指令不含 `-v`，因此沒有記錄實際數字。
