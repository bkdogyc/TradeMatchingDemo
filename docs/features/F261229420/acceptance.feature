@F261229420
Feature: 服務與串流的運作記錄
  營運方需要從 stderr 得知服務與每條串流的狀況，包含串流為何暫停或中斷。

  @F261229420-AC001
  Scenario: 服務啟動與停止都有記錄，stdout 不變
    When 營運方啟動服務，之後要求服務停止
    Then stderr 依序有服務啟動與服務停止的 Info 記錄
    And stdout 只有一行 "listening on" 加上實際位址

  @F261229420-AC002
  Scenario Outline: 串流的開始與結束都有記錄
    Given 服務已啟動
    When 一條串流送出 3 則請求並收完回報後，因<情況>而結束
    Then stderr 有該串流開始的 Info 記錄，含串流編號與來源位址
    And stderr 有同一編號的結束 Info 記錄，含持續時間、請求數 3 與結束原因

    Examples:
      | 情況         |
      | 客戶端取消   |
      | 服務停止     |

  @F261229420-AC003
  Scenario: 暫停處理指令時留下記錄且不洗版
    Given 一條串流的客戶端讀取緩慢，使服務在 1 秒內多次暫停處理它的指令
    When 該串流在 1 秒後再次暫停
    Then 第一次暫停留下一行含串流編號的 Warn 記錄
    And 同一秒內的其他暫停沒有產生記錄
    And 1 秒後的暫停記錄附上先前略過的筆數

  @F261229420-AC004
  Scenario Outline: 串流被服務中斷時留下原因
    When 一條串流因<原因>而被中斷
    Then stderr 有含該串流編號與「<原因>」的 Warn 記錄
    And 該串流的結束記錄也附上相同的原因

    Examples:
      | 原因               |
      | 客戶端停止讀取回報 |
      | 待送回報超過上限   |

  @F261229420-AC005
  Scenario Outline: 以記錄層級控制輸出
    Given 服務以記錄層級 <層級> 啟動
    When 一條串流正常下單後取消，另一條串流因客戶端停止讀取回報而被中斷
    Then stderr <Info 記錄> Info 記錄
    And stderr <Warn 記錄> Warn 記錄

    Examples:
      | 層級   | Info 記錄 | Warn 記錄 |
      | 未指定 | 有        | 有        |
      | info   | 有        | 有        |
      | warn   | 沒有      | 有        |
      | error  | 沒有      | 沒有      |

  @F261229420-AC006
  Scenario: 無法辨識的記錄層級使服務無法啟動
    When 營運方以記錄層級 "verbose" 啟動服務
    Then 服務沒有開始監聽，並回報記錄層級無效

  @F261229420-AC007
  Scenario: 正常處理的請求不產生記錄
    Given 服務以記錄層級 debug 啟動，且一條串流已開啟
    When 該串流送出 100 則請求並讀完所有回報
    Then 這段期間 stderr 沒有新增任何記錄
