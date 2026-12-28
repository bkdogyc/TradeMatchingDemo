# [F261228935] Implementation Plan

## 目標與範圍
- BDD version: B1
- References: requirements.md / acceptance.feature

## 技術方案
只改 `api/matching/v1/matching.proto` 的兩處註解，再用 X01 重新產生程式碼。

`NewOrder` 前的單位說明改為：

```
// 本服務所有的價格與數量（含回報中的剩餘數量與取消數量）都是整數，
// 1 代表 0.00000001。下單價格與數量、成交價格與數量、取消數量的範圍是
// 1 到 9223372036854775807；市價單的價格必須是 0。
```

金額溢位提醒維持原文。`TradeFill.remaining` 的註解改為：

```
// 該訂單成交後的剩餘數量，範圍是 0 到 9223372036854775806，完全成交時為 0。
```

## 影響檔案或模組
| Path / module | 預期變更 | 理由 |
|---|---|---|
| `api/matching/v1/matching.proto` | 修改註解 | FR-001、FR-002 |
| `api/matching/v1/matching.pb.go` | 重新產生 | 註解一致 |
| `api/matching/v1/comment_test.go` | 新增 | 驗收測試 |

## 實作任務
### T01 — 修正範圍註解
- Scenario IDs: AC001
- RED：`TestRangeComments` 讀取 `matching.proto` 與 `matching.pb.go`，兩者都必須含有上述兩段新說明，且不含「有效範圍是 1 到」。目前註解仍是舊文字，因此失敗。
- GREEN：修改註解並執行 X01。
- Dependencies: 無

## 驗收追蹤
| Scenario ID | Task | 測試層級 | 預定測試目標 |
|---|---|---|---|
| AC001 | T01 | 文件內容 | `TestRangeComments` |

## Tasks manifest
見 tasks.json。沒有 ADR，timeout 300 秒。

## 驗證命令
- V01 `go vet ./...`
- V02 `go test -count=1 -p 1 ./...`

## 風險、遷移與回復
- 測試比對註解文字，日後改寫說明時要一併更新。
- `matching.pb.go` 應只有註解改變；若本機 protoc 版本造成其他差異，停下回報。
- 沒有資料遷移；回復方式為還原 commit。

## Definition of Done
- 核准情境有驗證證據。
- 回歸檢查通過。
- verification.md 更新。

核准與進度記錄於 controller status（受控 JSON）；實際結果於 verification.md，不在本基線修改勾選。
