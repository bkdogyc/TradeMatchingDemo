# [F261228900] Implementation Plan

## 目標與範圍
- BDD version: B3
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 以 F261228962 完成的 `internal/matching.Engine` 為量測對象，也就是 gRPC 服務實際使用的核心（BR-004）。

## 技術方案
新增 `test/perf/throughput_test.go`（package `perf_test`），只經由 `matching.NewEngine`、`Submit`、`Sink` 等公開介面操作，不經過 gRPC，也不複製或替換核心。

### 任務模式
核心行為已存在，因此採用 `mode=existing`：只補驗證，不假造 RED。若吞吐量未達標或結果不正確，Worker 必須標為受阻並附上實測數字，由 Coordinator 重新規劃調校；**不得降低門檻、縮短量測時間、降低精度或放寬斷言**。

### 負載
- 8 個交易對，每個交易對一個送單 goroutine，賣方與買方各用一個 `Sink`。
- 開始前，每個交易對在兩側各掛 1,000 個不會成交的價位，讓委託簿有實際深度。
- 每批 512 張限價單：先 256 張賣單，再 256 張買單。
  - 賣價循環使用 16 個只在小數末幾位不同的價位，例如 `65000.00000000000000000001` 起。
  - 買價等於其中最高的賣價，因此全部交叉。
  - 同一批內每張訂單的數量相同，並使用到小數第 20 位（例如 `0.12345678901234567891`），批次之間可以不同。因此每張買單恰好吃完一張賣單，每筆成交都來自兩張獨立訂單（BR-002、BR-005）。
- `Submit` 會取得 slice 的所有權，所以每批都要建立新的 slice，不重複使用。價格與數量預先解析，量測中不解析字串（BR-003）。

### 吞吐量測試 `TestThroughput`（AC001）
- 暖機 1 秒後，連續量測至少 5 秒，以實際經過時間計算。
- 筆數以買方 `Sink` 實際收到的 `Trade` 事件計算，每筆成交只計一次（BR-001）。`Sink` 以 atomic 累計，並檢查成交編號逐一遞增、沒有重複或跳號。
- 停止送單後等待核心處理完（有期限），確認受理數等於送單數、買賣雙方的成交筆數都等於配對數。
- 所有交易對合計平均每秒少於 1,000,000 筆即失敗。無論成敗都以 `t.Logf` 輸出每秒成交筆數、量測秒數與 `GOMAXPROCS`。
- 不使用 `testing.Short` 或環境變數跳過。

### 正確性測試 `TestLoadCorrectness`（AC002）
- 以相同的負載產生方式，每個交易對送出約 25,000 組配對（合計約 400,000 張訂單），記錄所有事件後驗證：
  - 每張訂單恰好受理一次，且最後剩餘為 0。
  - 每個成交編號恰有買賣雙方各一筆，價格與數量相同，沒有遺漏或重複。
  - 同一交易對、同一價位的掛單依受理順序（訂單 ID 遞增）成交。
  - 買方委託總量、賣方委託總量與成交總量完全相等。以 `math/big` 將 `Decimal.String()` 換算為 10^-20 單位的整數後加總，不使用浮點數。
- 開始前掛入的深度訂單不計入上述配對，且不得成交。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `test/perf/throughput_test.go` | 新增 | 核心吞吐量與高負載正確性驗證 |

不修改 production code。

## 實作任務
### T01 — 核心吞吐量與高負載正確性
- Scenario IDs: AC001、AC002
- RED：不適用（`existing`）。
- GREEN：兩個測試都通過。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001 | T01 | 核心效能 | `TestThroughput` |
| AC002 | T01 | 核心 | `TestLoadCorrectness` |

## Tasks manifest
見 tasks.json。單一任務，沒有 ADR，不需要 tools，timeout 300 秒。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`（`-p 1` 讓吞吐量測試不與其他套件同時執行）
- V03 `go test -race -count=1 ./internal/...`（吞吐量不在 race 模式下量測）
- 通過的測試預設不顯示 `t.Logf` 的內容。要看實測數字時，由使用者執行 `go test -count=1 -v ./test/perf -run TestThroughput`。

## 風險、遷移與回復
- 結果受機器負載影響。失敗時先確認是否有其他高負載程式，不以重跑掩蓋穩定的未達標。
- 只新增測試，回復方式為還原 commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
