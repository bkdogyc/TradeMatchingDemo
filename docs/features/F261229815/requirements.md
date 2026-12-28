# [F261229815] 匯出耗時與計數指標 — Requirements

## 背景與目標
記錄只能看單一請求。要看出整體慢在哪一段、成交量與拒絕量的變化，需要全量統計的指標。目標是開啟觀測時，以 OTLP 匯出各階段耗時與計數。

## 範圍
- In scope: 以 OTLP（gRPC）匯出下表的指標；收集端位址設定；停止服務時送出剩餘資料。
- Out of scope: 追蹤與記錄的匯出（F261229627）、儀表板（F261229490）、Prometheus 拉取端點。

## 功能需求
| ID | 需求與驗收重點 |
|---|---|
| FR-001 | 開啟觀測時，定期把下表的指標送到收集端。 |
| FR-002 | 關閉觀測時不建立任何對外連線，即使已設定收集端位址。 |
| FR-003 | 收集端無法連線或沒有回應時，下單、成交與停止服務都不受影響。 |
| FR-004 | 停止服務時送出尚未匯出的指標，最多等待 5 秒。 |

| 名稱 | 類型 | 屬性 | 內容 |
|---|---|---|---|
| `matching.phase.duration` | histogram（秒） | `phase`；`queue`、`match`、`deliver` 另有 `symbol` | 各階段耗時 |
| `matching.request.duration` | histogram（秒） | 無 | 請求總時間 |
| `matching.commands` | counter | `type`、`symbol` | 送入撮合的有效指令 |
| `matching.rejections` | counter | `reason` | 被拒絕的指令，含找不到訂單的撤單 |
| `matching.trades` | counter | `symbol` | 成交筆數，一次成交計一筆 |
| `matching.streams.active` | up-down counter | 無 | 開啟中的串流數 |
| `matching.queue.length` | gauge | `symbol` | 各交易對等待撮合的批次數 |

## 商業規則
| ID | 規則 |
|---|---|
| BR-001 | 收集端位址取自 `OTEL_EXPORTER_OTLP_ENDPOINT`，未設定時為 `http://127.0.0.1:4317`。 |
| BR-002 | 服務名稱預設為 `tradematching`，可用 `OTEL_SERVICE_NAME` 覆寫。 |
| BR-003 | 指標統計所有請求，不受取樣影響。 |
| BR-004 | 未知交易對的名稱不得成為指標的屬性，避免客戶端製造無限多的時間序列。 |
| BR-005 | 耗時 histogram 的分界涵蓋 1 微秒到 10 秒。 |
| BR-006 | 匯出失敗只寫到 stderr。 |

## 非功能需求與限制
- 匯出在背景進行，不阻塞撮合與串流。
- 專案維持支援 Go 1.25，OpenTelemetry 套件固定在 v1.46.0；`google.golang.org/grpc` 會隨之由 v1.81.1 升到 v1.83.1。
- 撮合核心不依賴 OpenTelemetry。

## 待確認事項
無

## 驗收
參閱 acceptance.feature；核准狀態以 controller status（受控 JSON） 為準。
