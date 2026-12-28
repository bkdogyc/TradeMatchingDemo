# F261229490 Verification Report

## 實作摘要
- `deploy/observability/`：以 `grafana/otel-lgtm:0.44.0` 提供本機 Grafana 與 OTLP 接收端，連接埠只綁定本機，並自動載入「撮合服務」儀表板。
- `README.md`：補上三個參數、環境變數、六個階段的意義，以及找出最慢階段的步驟。
- `test/observability/`：檢查設定檔、儀表板與 README；儀表板的查詢以服務實際產生的指標比對。

## 證據

<!-- bdd-tdd:evidence:start -->

由 Controller 依實際執行紀錄產生，`report` 與 `finalize` 會覆寫本區塊。

- Approved: BDD B1 / Plan P1

- Change requests: 無

- Tests changed after RED: 無

### Scenario Traceability

| Scenario | Task | Result |
|---|---|---|
| F261229490-AC001 | T01 | Passed |
| F261229490-AC002 | T01 | Passed |
| F261229490-AC003 | T01 | Passed |
| F261229490-AC004 | T02 | Passed |

### TDD Evidence

| Task | Status | Expected RED | RED (log sha) | GREEN (log sha) | Blocker |
|---|---|---|---|---|---|
| T01 | done | deploy/observability 的 compose、provider 與儀表板尚不存在 | exit 1 (4fe886af88f9) | exit 0 (72d9ac3b18e4) | - |
| T02 | done | README 沒有觀測說明與新參數的預設值 | exit 1 (05ff3b53f63c) | exit 0 (b3d4bb026923) | - |

### Final Checks

| Check | Command | Result | Last run (log sha) |
|---|---|---|---|
| V01 | go vet ./... | Passed | exit 0 (e3b0c44298fc) |
| V02 | go test -count=1 -p 1 ./... | Passed | exit 0 (a2dba4633cb9) |
| V03 | go test -race -count=1 ./internal/... ./cmd/... | Passed | exit 0 (8dc5b89ad6a8) |

<!-- bdd-tdd:evidence:end -->

## Code Review
Coordinator 已讀過全部設定、文件與測試差異，沒有發現阻斷問題。獨立審查在交付後另行執行。

非阻斷問題：README 的 `OTEL_TRACES_SAMPLER_ARG` 一列寫「未設定時取樣比例 1%」，只在 `OTEL_TRACES_SAMPLER` 也未設定時成立；選用比例取樣器卻沒有給參數時，SDK 會全部取樣。F261229847 修改 README 時一併更正。

## 變更與偏差
- Commits：T01 `a6d0e71`、T02 `6401e47`。
- Changed files: `deploy/observability/compose.yaml`、`deploy/observability/dashboards.yaml`、`deploy/observability/matching.json`、`README.md`、`test/observability/dashboard_test.go`、`test/observability/readme_test.go`。
- Deviations: 無。
- Tests changed after RED: 無

## 未解決事項與限制
- 沒有失敗的核准測試。沒有執行 `gofmt -l .`，因為它不在核准的指令內。
- 沒有實際啟動容器。映像檔能否啟動、儀表板能否載入並顯示數值，須由人工確認（步驟見 goal.md）。
- 掛載路徑依映像檔的公開說明；指標名稱轉換依 Prometheus 的預設規則，沒有查到該映像檔實際採用的設定。
