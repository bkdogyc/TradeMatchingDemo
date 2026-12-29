package main

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"

	matchingv1 "tradematching/api/matching/v1"
)

const (
	msgCanceled = "客戶端取消"
	msgExpired  = "逾時"

	// clientDeadline 長於停止前的準備時間，短於停止期限。
	clientDeadline = 4 * time.Second
)

// TestStopReason 驗證 F261229095-AC001、F261229095-AC002。
func TestStopReason(t *testing.T) {
	t.Run("F261229095-AC001 停止期間客戶端取消", testCanceledReason)
	t.Run("F261229095-AC001 停止期間超過客戶端設定的期限", testExpiredReason)
	t.Run("F261229095-AC002 同一次停止中分別記下各串流的原因", testMixedReasons)
}

// endReasons 回傳各串流編號的結束原因。
func endReasons(t *testing.T, s *service) map[string]string {
	t.Helper()
	reasons := map[string]string{}
	for _, record := range s.stderr.records(t) {
		if record["msg"] == "串流結束" {
			reasons[record["stream"]] = record["reason"]
		}
	}
	return reasons
}

// expectWaiting 斷言服務停止後仍在等待串流。
func expectWaiting(t *testing.T, s *service) {
	t.Helper()
	select {
	case err := <-s.result:
		t.Fatalf("還有回報無法送出，run 卻已返回：%v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if reasons := endReasons(t, s); len(reasons) != 0 {
		t.Fatalf("串流提前結束：%v", reasons)
	}
}

func testCanceledReason(t *testing.T) {
	s := startService(t)
	c := stopReading(t, s)

	s.cancel()
	awaitRefused(t, s.address)
	expectWaiting(t, s)
	c.cancel()
	s.awaitRun(t, stopDeadline/2)

	if reasons := endReasons(t, s); len(reasons) != 1 || reasons["1"] != msgCanceled {
		t.Fatalf("結束原因 %v，want 串流 1 為「%s」", reasons, msgCanceled)
	}
	expectNoWarn(t, s)
}

// mutedConn 在 muted 關閉後擋住寫入，直到 released 關閉。
type mutedConn struct {
	net.Conn
	muted, released <-chan struct{}
}

func (c mutedConn) Write(p []byte) (int, error) {
	select {
	case <-c.muted:
		<-c.released
		return 0, net.ErrClosed
	default:
		return c.Conn.Write(p)
	}
}

func testExpiredReason(t *testing.T) {
	s := startService(t)
	// 到期的客戶端會送出 RST_STREAM，與服務端自己的期限競爭。擋住寫入後，服務端只能由自己的期限得知。
	muted, released := make(chan struct{}), make(chan struct{})
	dialer := func(ctx context.Context, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
		if err != nil {
			return nil, err
		}
		return mutedConn{Conn: conn, muted: muted, released: released}, nil
	}
	conn := dialService(t, s, append(smallWindows(), grpc.WithContextDialer(dialer))...)
	// 清理依相反順序執行，先解除寫入的阻擋，關閉連線才不必等待。
	t.Cleanup(func() { close(released) })

	ctx, cancel := context.WithTimeout(context.Background(), clientDeadline)
	t.Cleanup(cancel)
	deadline, _ := ctx.Deadline()
	stream, err := matchingv1.NewMatchingServiceClient(conn).Trade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(buys(unreadOrders)); err != nil {
		t.Fatalf("送出訂單：%v", err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatalf("接收回報：%v", err)
	}

	s.cancel()
	awaitRefused(t, s.address)
	close(muted)
	expectWaiting(t, s)
	if !time.Now().Before(deadline) {
		t.Fatal("期限在確認服務仍在等待之前已到")
	}
	s.awaitRun(t, stopDeadline/2+clientDeadline)

	if reasons := endReasons(t, s); len(reasons) != 1 || reasons["1"] != msgExpired {
		t.Fatalf("結束原因 %v，want 串流 1 為「%s」", reasons, msgExpired)
	}
	expectNoWarn(t, s)
}

func testMixedReasons(t *testing.T) {
	s := startService(t, "-shutdown-timeout", "2s")
	// 串流編號依開啟順序配置：1 由客戶端取消，2 等到強制中斷，3 閒置。
	canceled := stopReading(t, s)
	stopReading(t, s)
	idle := s.open(t)
	idle.exchange(1)

	s.cancel()
	awaitRefused(t, s.address)
	idle.expectStopped()
	canceled.cancel()
	s.awaitRun(t, stopDeadline/2)

	want := map[string]string{"1": msgCanceled, "2": msgStopped, "3": msgStopped}
	reasons := endReasons(t, s)
	for stream, reason := range want {
		if reasons[stream] != reason {
			t.Errorf("串流 %s 的結束原因 %q，want %q", stream, reasons[stream], reason)
		}
	}
	if len(reasons) != len(want) {
		t.Errorf("結束記錄 %v，want %d 條", reasons, len(want))
	}
	expectForced(t, s.stderr)
}
