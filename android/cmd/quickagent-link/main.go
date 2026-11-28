package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"quickagent/internal/protocol"
)

func main() {
	// Multi-call busybox style: when invoked as quickagent-curl (or with curl flags directly), run curl bridge.
	exeBase := strings.ToLower(filepath.Base(os.Args[0]))
	if strings.Contains(exeBase, "curl") {
		os.Exit(runCurlBridge(os.Args[1:]))
	}
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}
	if strings.HasPrefix(os.Args[1], "-") {
		os.Exit(runCurlBridge(os.Args[1:]))
	}

	switch os.Args[1] {
	case "curl":
		os.Exit(runCurlBridge(os.Args[2:]))
	case "daemon":
		os.Exit(runDaemon())
	case "sync-config":
		curlWrapper := defaultCurlWrapper
		selectedModel := ""
		forceActivate := false
		for i := 2; i < len(os.Args); i++ {
			switch os.Args[i] {
			case "--activate":
				forceActivate = true
			case "--model":
				if i+1 < len(os.Args) {
					i++
					selectedModel = os.Args[i]
				}
			default:
				if !strings.HasPrefix(os.Args[i], "-") {
					curlWrapper = os.Args[i]
				}
			}
		}
		if err := syncProvidersConfig(curlWrapper, selectedModel, forceActivate); err != nil {
			fmt.Fprintf(os.Stderr, "sync-config 失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Println("providers.json 已同步电脑端分析接口")
	case "mode":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "用法: quickagent-link mode <pc-quick-solve|pc-fast-answer|pc-deep-solve|pc-upload-only|pc-translate|pc-auto>")
			os.Exit(1)
		}
		model := os.Args[2]
		if err := syncProvidersConfig(defaultCurlWrapper, model, true); err != nil {
			fmt.Fprintf(os.Stderr, "切换模式失败: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("已切换至电脑端分析模式：%s\n", model)
	case "pair":
		os.Exit(cmdPair(os.Args[2:]))
	case "status":
		os.Exit(cmdStatus())
	case "capture":
		action := "solve"
		if len(os.Args) >= 3 {
			action = normalizeCLIAction(os.Args[2])
		}
		os.Exit(cmdCapture(action))
	case "upload":
		if len(os.Args) < 3 {
			fmt.Fprintln(os.Stderr, "用法: quickagent-link upload <图片路径> [solve|fast|deep|translate|upload]")
			os.Exit(1)
		}
		action := "solve"
		if len(os.Args) >= 4 {
			action = normalizeCLIAction(os.Args[3])
		}
		os.Exit(cmdUpload(os.Args[2], action))
	case "doctor":
		os.Exit(cmdDoctor())
	case "version":
		fmt.Printf("quickagent-link %s\n", protocol.Version)
	default:
		printUsage()
		os.Exit(1)
	}
}

func normalizeCLIAction(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "upload", "upload_only", "inbox":
		return "upload_only"
	case "fast", "fast_solve", "answer":
		return "fast_solve"
	case "deep", "deep_solve":
		return "deep_solve"
	case "translate", "tr":
		return "translate"
	case "identify", "auto":
		return "identify"
	default:
		return "solve"
	}
}

func cmdPair(args []string) int {
	st := loadPairState()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	// Manual IP[:port] [pin]
	if len(args) >= 1 && !strings.HasPrefix(args[0], "-") {
		host, port := parseHostPort(args[0], protocol.DefaultHTTPPort)
		pin := ""
		if len(args) >= 2 {
			pin = args[1]
		}
		res, err := pairWithPC(ctx, st, host, port, pin)
		if err != nil {
			if res != nil && res.RequirePIN {
				fmt.Fprintf(os.Stderr, "电脑端开启了配对码验证，请执行: sh QuickAgent.sh pair %s:%d <6位配对码>\n", host, port)
				return 2
			}
			fmt.Fprintf(os.Stderr, "配对失败: %v\n", err)
			return 1
		}
		fmt.Printf("配对成功！电脑端：%s (%s:%d)\n", st.ServerName, st.Host, st.Port)
		return 0
	}

	fmt.Println("正在局域网内自动搜索 QuickAgent 电脑端...")
	servers, err := discoverLAN(ctx, st, 4*time.Second)
	if err != nil && len(servers) == 0 {
		fmt.Fprintf(os.Stderr, "局域网扫描失败: %v\n", err)
		return 1
	}
	if len(servers) == 0 {
		fmt.Fprintln(os.Stderr, "未发现局域网内的 QuickAgent 电脑端。")
		fmt.Fprintln(os.Stderr, "请确认电脑端已启动且与手机在同一 Wi-Fi，或手动配对：sh QuickAgent.sh pair <电脑IP>:18920")
		return 1
	}
	for _, srv := range servers {
		fmt.Printf("发现电脑端：%s (%s:%d)\n", srv.ServerName, srv.Host, srv.HTTPPort)
		res, err := pairWithPC(ctx, st, srv.Host, srv.HTTPPort, "")
		if err == nil {
			fmt.Printf("自动配对成功！电脑端：%s (%s:%d)\n", st.ServerName, st.Host, st.Port)
			return 0
		}
		if res != nil && res.RequirePIN {
			fmt.Fprintf(os.Stderr, "电脑端 %s 需要配对码，请执行: sh QuickAgent.sh pair %s:%d <配对码>\n", srv.ServerName, srv.Host, srv.HTTPPort)
			return 2
		}
		fmt.Fprintf(os.Stderr, "尝试配对 %s 失败: %v\n", srv.Host, err)
	}
	return 1
}

func cmdStatus() int {
	st := loadPairState()
	fmt.Printf("设备名称：%s (ID: %s)\n", st.DeviceName, st.DeviceID)
	if !st.IsPaired() {
		fmt.Println("配对状态：未配对（局域网守护进程会自动发现电脑端，也可运行 sh QuickAgent.sh pair）")
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	online := pingPC(ctx, st.Host, st.Port, st.Token)
	stateText := "离线"
	if online {
		stateText = "在线"
	}
	fmt.Printf("已配对电脑：%s (%s:%d) [%s]\n", st.ServerName, st.Host, st.Port, stateText)
	if st.CallbackPort > 0 {
		fmt.Printf("远程截屏端口：%d\n", st.CallbackPort)
	}
	return 0
}

func cmdCapture(action string) int {
	st := loadPairState()
	png, err := captureScreenPNG()
	if err != nil {
		fmt.Fprintf(os.Stderr, "截屏失败: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	fmt.Printf("截图完成 (%d KB)，正在上传到电脑端 (%s)...\n", len(png)/1024, action)
	if err := uploadBytesToPC(ctx, st, png, action, "phone-full", true); err != nil {
		fmt.Fprintf(os.Stderr, "上传失败: %v\n", err)
		return 1
	}
	return 0
}

func cmdUpload(filePath, action string) int {
	st := loadPairState()
	raw, err := os.ReadFile(filePath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取图片失败: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	fmt.Printf("正在上传 %s (%d KB) 到电脑端 (%s)...\n", filepath.Base(filePath), len(raw)/1024, action)
	if err := uploadBytesToPC(ctx, st, raw, action, "phone-file", true); err != nil {
		fmt.Fprintf(os.Stderr, "上传失败: %v\n", err)
		return 1
	}
	return 0
}

func cmdDoctor() int {
	st := loadPairState()
	fmt.Printf("QuickAgent LAN Link v%s 诊断\n", protocol.Version)
	fmt.Printf("- 配置目录：%s\n", configDir())
	fmt.Printf("- 设备标识：%s (%s)\n", st.DeviceName, st.DeviceID)
	ifaces := protocol.LocalIPv4Interfaces()
	if len(ifaces) == 0 {
		fmt.Println("- 本机局域网 IP：未检测到可用 IPv4 接口")
	} else {
		var ips []string
		for _, it := range ifaces {
			ips = append(ips, fmt.Sprintf("%s(%s)", it.IP.String(), it.Name))
		}
		fmt.Printf("- 本机局域网 IP：%s\n", strings.Join(ips, ", "))
	}
	if _, err := os.Stat(realCurlPath()); err == nil {
		fmt.Printf("- 系统 curl：正常 (%s)\n", realCurlPath())
	} else {
		fmt.Printf("- 系统 curl：未找到 (%s)\n", realCurlPath())
	}
	if _, err := os.Stat(providersPath()); err == nil {
		fmt.Printf("- providers.json：已存在 (%s)\n", providersPath())
	} else {
		fmt.Printf("- providers.json：未初始化\n")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if st.IsPaired() && pingPC(ctx, st.Host, st.Port, st.Token) {
		fmt.Printf("- 电脑端连接：正常 -> %s (%s:%d)\n", st.ServerName, st.Host, st.Port)
	} else {
		servers, _ := discoverLAN(ctx, st, 2500*time.Millisecond)
		if len(servers) > 0 {
			fmt.Printf("- 局域网扫描：发现 %d 台电脑端（首台 %s @ %s:%d）\n", len(servers), servers[0].ServerName, servers[0].Host, servers[0].HTTPPort)
		} else {
			fmt.Println("- 局域网扫描：暂未发现电脑端（请检查同一 Wi-Fi 及电脑防火墙 UDP 18921 / TCP 18920）")
		}
	}
	return 0
}

func parseHostPort(s string, defaultPort int) (string, int) {
	if h, p, err := net.SplitHostPort(s); err == nil {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			return h, n
		}
		return h, defaultPort
	}
	return strings.TrimSpace(s), defaultPort
}

func printUsage() {
	fmt.Println("QuickAgent LAN Link - 手机端局域网协同与截图上传桥接")
	fmt.Println("用法:")
	fmt.Println("  quickagent-link daemon                    后台运行局域网自动配对与远程截屏服务")
	fmt.Println("  quickagent-link pair [IP:端口] [配对码]   局域网自动配对或手动配对")
	fmt.Println("  quickagent-link status                    查看配对状态与电脑端连接")
	fmt.Println("  quickagent-link capture [solve|fast|deep|translate|upload]  截屏并上传到电脑端")
	fmt.Println("  quickagent-link upload <图片> [模式]      上传本地图片到电脑端")
	fmt.Println("  quickagent-link mode <模型名>             切换电脑端默认分析模式")
	fmt.Println("  quickagent-link sync-config [--activate]  同步电脑端接口至 providers.json")
	fmt.Println("  quickagent-link doctor                    网络与配置诊断")
}
