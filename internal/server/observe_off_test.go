package server

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
)

// countingStream 交出一則請求後等到串流取消，每則回應送到 responses。
type countingStream struct {
	grpc.ServerStream // 未用到的方法

	ctx       context.Context
	requests  chan *matchingv1.TradeRequest
	responses chan *matchingv1.TradeResponse
}

func (s *countingStream) Context() context.Context { return s.ctx }

func (s *countingStream) Recv() (*matchingv1.TradeRequest, error) {
	select {
	case request := <-s.requests:
		return request, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

func (s *countingStream) Send(response *matchingv1.TradeResponse) error {
	select {
	case s.responses <- response:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// TestObserveOff 驗證 F261229890-AC006：關閉觀測時不量測任何階段的時間。
func TestObserveOff(t *testing.T) {
	var calls atomic.Int64
	original := observeNow
	observeNow = func() time.Time {
		calls.Add(1)
		return original()
	}
	t.Cleanup(func() { observeNow = original })

	// run 送出一則會暫停等待額度、含拒絕與撤單失敗的請求並收完回報。
	run := func(t *testing.T, observe *ObserveConfig) {
		const resting = 100
		engine, err := matching.NewEngine([]string{"BTC-USDT"})
		if err != nil {
			t.Fatal(err)
		}
		defer engine.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		stream := &countingStream{
			ctx:       ctx,
			requests:  make(chan *matchingv1.TradeRequest, 1),
			responses: make(chan *matchingv1.TradeResponse),
		}
		order := func(quantity int64) *matchingv1.Command {
			return &matchingv1.Command{Symbol: "BTC-USDT", Action: &matchingv1.Command_NewOrder{
				NewOrder: &matchingv1.NewOrder{Side: matchingv1.Side_SIDE_BUY, Price: 1, Quantity: quantity},
			}}
		}
		commands := []*matchingv1.Command{order(0), {Symbol: "BTC-USDT", Action: &matchingv1.Command_CancelOrder{
			CancelOrder: &matchingv1.CancelOrder{OrderId: 1 << 40},
		}}}
		for range resting {
			commands = append(commands, order(1))
		}
		stream.requests <- &matchingv1.TradeRequest{Commands: commands}

		done := make(chan struct{})
		s := New(engine, Config{MaxPendingReports: 16, Observe: observe})
		go func() {
			defer close(done)
			s.Trade(stream)
		}()

		// 先不讀取，讓接收端用完額度而等待。
		time.Sleep(50 * time.Millisecond)
		for received := 0; received < len(commands); {
			select {
			case response := <-stream.responses:
				received += len(response.GetReports())
			case <-ctx.Done():
				t.Fatalf("只收到 %d 筆回報，want %d", received, len(commands))
			}
		}
		cancel()
		<-done
	}

	run(t, nil)
	if n := calls.Load(); n != 0 {
		t.Fatalf("關閉觀測時量測了 %d 次時間，want 0", n)
	}
	run(t, &ObserveConfig{})
	if calls.Load() == 0 {
		t.Fatal("開啟觀測時沒有量測時間")
	}
}
