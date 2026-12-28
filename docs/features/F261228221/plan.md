# [F261228221] Implementation Plan

## 目標與範圍
- BDD version: B2
- References: requirements.md / acceptance.feature
- Design / ADR: 無新增 ADR，設計寫在本文件。
- 前置功能 F261228127 已把價格與數量改為 int64。

## 技術方案
所有重複使用的空間都由各交易對的專屬 goroutine 獨占，不需要鎖，也不使用 `sync.Pool`。公開介面不變。

### `internal/matching/engine.go`：事件暫存空間
- 每個交易對保留一份暫存空間：以 `Sink` 為鍵的索引，加上依首次出現順序排列的「sink 與事件 slice」清單。`emit` 閉包在 `run` 開始時建立一次，不再每批建立。
- 每批結束後逐一呼叫 `Deliver`，再清除索引與清單中的 sink 參照，事件 slice 則截為長度 0 留用。`Sink.Deliver` 的約定本來就禁止保留 `events`，`session` 也會複製內容，因此可以安全重複使用。
- 保留上限：每個交易對留用的事件容量合計不超過 16,384 筆（約 900 KB），超過的 slice 直接丟棄。`Process` 每次最多約 4,096 筆，因此一般負載不會反覆配置。
- `Process` 的事件上限仍只計算送單方 sink 的事件數，每批每個 sink 仍只呼叫一次 `Deliver`。

### `internal/matching/book.go`：掛單與價位物件
- `Book` 增加掛單與價位各一條空閒串列，`rest` 優先取用，`remove` 在物件離開委託簿後歸還。零值的 `Book` 仍可直接使用。
- 歸還時把物件全部欄位清為零值，特別是 `sink`、`prev`、`next`，避免已結束的串流被留住，或沿用舊的鏈結。
- `Cancel` 必須先取出剩餘數量再移除掛單，因為移除後物件已清空。
- 保留上限：每個 `Book` 最多留用 4,096 個掛單物件與 1,024 個價位物件，超過的交給 GC。
- 訂單 ID 索引仍使用 map，不需另外處理。ID 不會重複，所以重複使用物件不會讓舊 ID 指到新掛單。

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `internal/matching/engine.go` | 重複使用事件暫存空間 | FR-001、FR-003 |
| `internal/matching/book.go` | 重複使用掛單與價位物件 | FR-001、FR-003 |
| `internal/matching/reuse_test.go` | 新增 | AC002、AC003 |
| `internal/server/reuse_test.go` | 新增 | AC004 |
| `test/perf/alloc_test.go` | 新增 | AC001、AC005、AC006 |

## 實作任務
### T01 — 重複使用事件暫存空間、掛單與價位物件
- Scenario IDs: AC001～AC006
- RED：`TestAllocation` 因配置次數與位元組數超過門檻而失敗。其他情境在目前的實作上應該就會通過，用來防止重複使用造成錯誤。
  - `test/perf/alloc_test.go`：
    - `TestAllocation`（AC001）：沿用 `throughput_test.go` 的負載與 `startMarkets`（含兩側深度），`Sink` 只計數、不記錄事件。
      - 先建立所有批次的訂單，再暖機並等待處理完，然後以 `runtime.ReadMemStats` 的 `Mallocs` 與 `TotalAlloc` 差值，除以量測期間的成交筆數。
      - 量測期間合計至少 100,000 筆成交，並確認實際成交筆數正確。
      - 門檻為每筆成交 0.05 次與 64 位元組，並以 `t.Logf` 輸出實測值。
    - `TestReleaseAfterCancel`（AC005）：單一交易對掛入 1,000,000 張不成交的買單，分散在 1,000 個價位，再全部撤銷。
      - 比較開始前、全部掛單仍在、全部撤銷後三個時間點，各自回收垃圾後的 `HeapAlloc`。
      - 核對受理與撤銷各 1,000,000 筆，量測時不能持有訂單清單。
    - `TestReleaseSink`（AC006）：以 `weak.Pointer` 觀察一個 sink，它的訂單分別經由成交與撤銷離開委託簿。移除所有參照，由其他 sink 處理一批訂單並回收後，weak pointer 必須為 nil。
  - `internal/matching/reuse_test.go` 的 `TestReuse`：
    - AC002：掛單 A 完全成交或撤銷後掛入 B，以 A 的 ID 撤單被拒絕，B 仍以原價格與數量完整成交。買賣兩側都要驗證。
    - AC003：同一批價位反覆掛單、成交與撤單，次數足以超過兩種物件的保留上限，清空後再掛入多個價位、每價位多張的賣單，逐筆核對全部事件。經由 `Engine` 以多個 sink 再驗證一次，確認回報只送給所屬的 sink，且先收到的內容不變。
  - `internal/server/reuse_test.go` 的 `TestReportsSurviveReuse`（AC004）：使用 `limit_test.go` 的假串流，讓 `Send` 阻塞，使多筆成交回報留在佇列。接著由其他 sink 直接對引擎送入多批價格與數量不同的訂單，再放行並逐筆核對原本回報的內容與順序。
- GREEN：依技術方案修改 `engine.go` 與 `book.go`。
- 若仍超過門檻，先找出配置來源再修正，不得放寬門檻、減少深度或改變負載。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001 | T01 | 核心公開介面 | `TestAllocation` |
| AC002、AC003 | T01 | 核心 | `TestReuse` |
| AC004 | T01 | `Server.Trade` 加假串流 | `TestReportsSurviveReuse` |
| AC005 | T01 | 核心公開介面 | `TestReleaseAfterCancel` |
| AC006 | T01 | 核心公開介面 | `TestReleaseSink` |

## Tasks manifest
見 tasks.json。兩部分的修改共用同一個配置量門檻，無法各自驗證 AC001，因此合併為一個任務。沒有 ADR，timeout 300 秒。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`（含吞吐量與配置量驗證）
- V03 `go test -race -count=1 ./internal/...`

Go 的每個測試套件是獨立行程，因此其他套件同時執行不影響記憶體量測。`test/perf` 內的測試不得使用 `t.Parallel`。

## 風險、遷移與回復
- 重複使用物件最主要的風險是沿用舊資料，由 AC002～AC004 與 race 檢查防止。
- 日後若有 `Sink` 在 `Deliver` 返回後仍保留 `events`，內容會被覆寫。介面註解已禁止，本次不放寬。
- 訂單 ID 索引在大量掛單撤銷後不會縮小，保留量與曾經的最大掛單數成正比。這是既有行為，AC005 的門檻已包含這部分。
- 索引在增減過程中偶爾會重新配置，次數取決於 Go 版本，是 AC001 最可能接近門檻的部分。
- 沒有資料遷移；回復方式為還原 commit。

## Definition of Done
- 核准情境均有適當驗證證據。
- 必要測試、回歸及建置檢查通過。
- 無未核准的重大變更及已知必要驗收缺口。
- controller status（受控 JSON） 與 verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
