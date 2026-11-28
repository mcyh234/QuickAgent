package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"quickagent/internal/protocol"
	"quickagent/pc/internal/desktop"
	"quickagent/pc/internal/discovery"
	"quickagent/pc/internal/server"
	"quickagent/pc/internal/store"
)

func main() {
	httpPort := flag.Int("port", protocol.DefaultHTTPPort, "HTTP 监听端口")
	udpPort := flag.Int("udp-port", protocol.DefaultUDPPort, "局域网自动发现 UDP 端口")
	dataDir := flag.String("data-dir", "", "数据与截图存储目录（默认程序同目录 data）")
	headless := flag.Bool("headless", false, "仅运行后台服务，不打开桌面窗口")
	noBrowser := flag.Bool("no-browser", false, "兼容参数：等同于 -headless，不自动打开界面")
	useBrowser := flag.Bool("browser", false, "强制使用系统浏览器打开，而非原生独立窗口")
	flag.Parse()

	dir := *dataDir
	if dir == "" {
		if exe, err := os.Executable(); err == nil {
			dir = filepath.Join(filepath.Dir(exe), "data")
		} else {
			dir = "data"
		}
	}

	st, err := store.New(dir)
	if err != nil {
		log.Fatalf("初始化数据目录失败 (%s): %v", dir, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	disc := discovery.NewService(*udpPort, *httpPort, st.GetSettings)
	if err := disc.Start(ctx); err != nil {
		log.Printf("[警告] 局域网 UDP 自动发现启动失败（端口 %d 可能被占用）: %v", *udpPort, err)
	} else {
		log.Printf("[发现] 局域网自动配对广播已启动 (UDP :%d)", *udpPort)
	}

	srv := server.New(st, *httpPort, *udpPort)
	httpServer := &http.Server{
		Addr:              fmt.Sprintf(":%d", *httpPort),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp4", httpServer.Addr)
	if err != nil {
		log.Fatalf("监听端口 :%d 失败: %v", *httpPort, err)
	}

	printBanner(*httpPort, *udpPort, dir, st.GetSettings())

	serverErrCh := make(chan error, 1)
	go func() {
		if err := httpServer.Serve(ln); err != nil && err != http.ErrServerClosed {
			serverErrCh <- err
		}
		close(serverErrCh)
	}()

	shutdownServer := func() {
		stop()
		shutCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutCtx)
	}

	localURL := fmt.Sprintf("http://127.0.0.1:%d", *httpPort)

	// Default on Windows: launch standalone native WebView2 desktop window (no browser dependency).
	if !*headless && !*noBrowser && !*useBrowser {
		var winCtrl *desktop.Controller
		go func() {
			<-ctx.Done()
			if winCtrl != nil {
				winCtrl.Close()
			}
		}()

		err := desktop.Run(desktop.Options{
			Title:        "QuickAgent",
			URL:          localURL,
			UserDataDir:  filepath.Join(dir, "webview2"),
			MinWidth:     860,
			MinHeight:    640,
			DarkTitleBar: true,
			CaptionColor: 0x111318,
			OnReady: func(ctrl *desktop.Controller) {
				winCtrl = ctrl
				srv.SetDesktopController(ctrl)
			},
		})
		if err == nil {
			shutdownServer()
			return
		}
		log.Printf("[提示] 原生桌面窗口未能启动 (%v)，自动降级为独立应用窗口模式", err)
		openStandaloneFallback(localURL)
	} else if *useBrowser && !*headless && !*noBrowser {
		go func() {
			time.Sleep(250 * time.Millisecond)
			openBrowser(localURL)
		}()
	}

	select {
	case <-ctx.Done():
		log.Println("正在安全关闭 QuickAgent 电脑端...")
		shutdownServer()
	case err := <-serverErrCh:
		if err != nil {
			log.Fatalf("HTTP 服务异常退出: %v", err)
		}
	}
}

func printBanner(httpPort, udpPort int, dataDir string, cfg protocol.PCSettings) {
	fmt.Println("============================================================")
	fmt.Printf("  QuickAgent 电脑端工作台 v%s\n", protocol.Version)
	fmt.Println("============================================================")
	fmt.Printf("  电脑名称   : %s\n", cfg.ServerName)
	fmt.Printf("  本机访问   : http://127.0.0.1:%d\n", httpPort)
	ifaces := protocol.LocalIPv4Interfaces()
	for _, it := range ifaces {
		fmt.Printf("  局域网地址 : http://%s:%d  (%s)\n", it.IP.String(), httpPort, it.Name)
	}
	fmt.Printf("  自动发现   : UDP :%d  (自动配对: %v | 配对码: %s)\n", udpPort, cfg.AutoPair, cfg.PairPIN)
	fmt.Printf("  数据目录   : %s\n", dataDir)
	fmt.Println("------------------------------------------------------------")
	fmt.Println("  手机端执行 su -c \"sh /sdcard/QuickAgent.sh\" 将在局域网内自动配对。")
	fmt.Println("============================================================")
}

func openStandaloneFallback(url string) {
	if runtime.GOOS == "windows" {
		// Try Edge/Chrome chromeless app window before falling back to browser tab
		candidates := []string{
			filepath.Join(os.Getenv("ProgramFiles(x86)"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Microsoft", "Edge", "Application", "msedge.exe"),
			filepath.Join(os.Getenv("ProgramFiles"), "Google", "Chrome", "Application", "chrome.exe"),
		}
		for _, bin := range candidates {
			if bin != "" {
				if _, err := os.Stat(bin); err == nil {
					if err := exec.Command(bin, "--app="+url, "--window-size=1280,880").Start(); err == nil {
						return
					}
				}
			}
		}
	}
	openBrowser(url)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
