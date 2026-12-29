// Command matching 啟動限價單撮合的 gRPC 服務。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"google.golang.org/grpc"

	matchingv1 "tradematching/api/matching/v1"
	"tradematching/internal/matching"
	"tradematching/internal/server"
	"tradematching/internal/telemetry"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// shutdownTimeout 是停止服務時送出剩餘指標、追蹤與記錄的期限。
const shutdownTimeout = 5 * time.Second

// stopTimeout 是停止服務時等各串流送完回報的預設期限，逾期強制中斷。
const stopTimeout = 10 * time.Second

// connectionTimeout 是新連線完成交握的期限。停止時會先等進行中的交握，須短於 stopTimeout。
// -shutdown-timeout 短於它時，強制中斷可能延後到交握逾時。
const connectionTimeout = 5 * time.Second

// wrapUpTimeout 是強制中斷前放棄未處理的指令後，等其他串流送完回報的時間。
const wrapUpTimeout = time.Second

// logLevels 是 -log-level 接受的值。
var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug,
	"info":  slog.LevelInfo,
	"warn":  slog.LevelWarn,
	"error": slog.LevelError,
}

// run 啟動服務直到 ctx 取消。開始監聽後在 stdout 輸出實際位址，運作記錄寫到 stderr。
// 委託簿只在記憶體中，返回後即消失。
func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("matching", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "127.0.0.1:50051", "監聽位址")
	symbols := flags.String("symbols", "", "可交易的交易對，以逗號分隔（必填）")
	logLevel := flags.String("log-level", "info", "記錄層級：debug、info、warn、error")
	observe := flags.Bool("observe", false, "記錄每則請求的各階段耗時與慢請求，並以 OTLP 匯出指標、追蹤與記錄")
	slowRequest := flags.Duration("slow-request", 100*time.Millisecond, "慢請求門檻，須大於 0；開啟 -observe 時生效")
	stopAfter := flags.Duration("shutdown-timeout", stopTimeout, "停止期限：停止服務時等各串流送完回報的時間，須大於 0")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *symbols == "" {
		return errors.New("matching: 必須以 -symbols 指定交易對")
	}
	level, ok := logLevels[*logLevel]
	if !ok {
		return fmt.Errorf("matching: 無法辨識的記錄層級 %q", *logLevel)
	}
	if *slowRequest <= 0 {
		return fmt.Errorf("matching: 慢請求門檻必須大於 0，收到 %v", *slowRequest)
	}
	if *stopAfter <= 0 {
		return fmt.Errorf("matching: 停止期限必須大於 0，收到 %v", *stopAfter)
	}
	handler := slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level})
	// 開啟觀測時 logger 會換成同時送往收集端的記錄器。
	logger := slog.New(handler)
	config := server.Config{}

	symbolList := strings.Split(*symbols, ",")
	engine, err := matching.NewEngine(symbolList)
	if err != nil {
		return err
	}
	// 依序停止 gRPC 服務、送出剩餘資料、關閉引擎。
	defer engine.Close()

	if *observe {
		// 匯出錯誤只寫 stderr，否則失敗訊息會再送往收集端。
		local := logger
		exporting, err := telemetry.Start(context.Background(), symbolList, engine.QueueLength, local)
		if err != nil {
			return err
		}
		defer func() {
			// ctx 此時已取消，另設期限。
			ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
			defer cancel()
			if err := exporting.Shutdown(ctx); err != nil {
				local.Error("停止匯出失敗", "error", err)
			}
		}()
		logger = exporting.Logger(handler)
		config.Observe = &server.ObserveConfig{SlowRequest: *slowRequest, Metrics: exporting.Metrics, Tracer: exporting.Tracer}
	}
	config.Logger = logger

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	// WaitForHandlers 讓 Stop 等到各串流寫完結束記錄。
	grpcServer := grpc.NewServer(grpc.WaitForHandlers(true), grpc.ConnectionTimeout(connectionTimeout))
	service := server.New(engine, config)
	matchingv1.RegisterMatchingServiceServer(grpcServer, service)

	if _, err := fmt.Fprintf(stdout, "listening on %s\n", listener.Addr()); err != nil {
		listener.Close()
		return err
	}
	logger.Info("服務啟動", "address", listener.Addr().String(), "symbols", *symbols)
	served := make(chan error, 1)
	go func() { served <- grpcServer.Serve(listener) }()

	select {
	case <-ctx.Done():
		stopGracefully(grpcServer, service, logger, *stopAfter)
		err = nil
	case err = <-served:
		service.NotifyStop()
		grpcServer.Stop()
	}
	logger.Info("服務停止")
	return err
}

// stopGracefully 停止受理後，等各串流送完回報並關閉連線。超過 limit 或再收到停止訊號時，
// 放棄尚未處理的指令，收尾最多 wrapUpTimeout 後強制中斷剩餘串流。
func stopGracefully(grpcServer *grpc.Server, service *server.Server, logger *slog.Logger, limit time.Duration) {
	// 在停止受理之前登記，客戶端觀察到停止開始時，下一個訊號一定收得到。
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	service.Drain()
	// 只等串流結束不夠：傳輸緩衝區中的回報與結束狀態要到連線關閉才確定送出。
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		grpcServer.GracefulStop()
	}()
	select {
	case <-stopped:
		return
	case <-time.After(limit):
	case <-signals:
	}
	// 沒有處理中的訊息時，其他串流早已正常結束，不需收尾。
	wrappedUp := false
	if service.Abandon() {
		select {
		case <-stopped:
			wrappedUp = true
		case <-time.After(wrapUpTimeout):
		}
	}
	// 訊息恰好在期限時處理完，沒有任何串流受影響時不記錄。
	if streams := service.Interrupted(); streams > 0 || !wrappedUp {
		logger.Warn("強制中斷剩餘串流", "streams", streams)
	}
	if !wrappedUp {
		service.NotifyStop()
		grpcServer.Stop()
		<-stopped
	}
}
