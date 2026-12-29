@F261229246
Feature: 調整停止期限與強制停止
  營運方需要讓停止時間配合部署環境的寬限期，並在必要時立刻停止服務。

  @F261229246-AC001
  Scenario: 依設定的期限強制中斷
    Given 服務以停止期限 1 秒啟動
    And 一條串流的客戶端停止讀取，仍有回報無法送出
    When 營運方要求服務停止
    Then 服務在停止訊號後 1 秒到 5 秒之間強制中斷該串流，並以結束碼 0 結束
    And stderr 有一行強制中斷的 Warn 記錄，串流數為 1

  @F261229246-AC002
  Scenario Outline: 無效的停止期限使服務無法啟動
    When 營運方以停止期限 "<期限>" 啟動服務
    Then 服務沒有開始監聽，並回報停止期限無效

    Examples:
      | 期限 |
      | 0s   |
      | -1s  |
      | abc  |

  @F261229246-AC003
  Scenario Outline: 第二次停止訊號立即強制中斷
    Given 服務以停止期限 1 分鐘啟動且未開啟觀測
    And 服務收到 SIGTERM 後，正在等待一條客戶端停止讀取的串流
    When 服務再收到一次 <訊號>
    Then 服務在 5 秒內強制中斷該串流，並以結束碼 0 結束
    And stderr 有一行強制中斷的 Warn 記錄，串流數為 1
    And stderr 最後一行是服務停止的 Info 記錄

    Examples:
      | 訊號    |
      | SIGINT  |
      | SIGTERM |

  @F261229246-AC004
  Scenario: 使用說明與服務的停止行為一致
    When 營運方查閱 README 的啟動參數
    Then 參數表列出 -shutdown-timeout，預設值與服務實際的預設值相同
    And README 說明停止時處理完已收到的訊息、逾期強制中斷，以及第二次訊號立即中斷
