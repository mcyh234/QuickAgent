package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"quickagent/internal/protocol"
)

type DiscoveredServer struct {
	ServerID   string
	ServerName string
	Host       string
	HTTPPort   int
	AutoPair   bool
	RequirePIN bool
	Version    string
}

func discoveryUDPPort() int {
	if v := strings.TrimSpace(os.Getenv("QUICKAGENT_UDP_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return protocol.DefaultUDPPort
}

// discoverLAN broadcasts UDP discovery probes across all active LAN subnets and multicast,
// returning discovered QuickAgent PC instances.
func discoverLAN(ctx context.Context, st *PairState, timeout time.Duration) ([]DiscoveredServer, error) {
	udpPort := discoveryUDPPort()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return nil, fmt.Errorf("listen udp: %w", err)
	}
	defer conn.Close()

	// Also optionally listen to multicast beacons on udpPort (best-effort; ignore if port busy)
	mcastCh := make(chan DiscoveredServer, 8)
	mcastStop := make(chan struct{})
	go listenMulticastBeacons(udpPort, mcastCh, mcastStop)
	defer close(mcastStop)

	probe := protocol.DiscoveryPacket{
		Magic:      protocol.DiscoveryMagic,
		Type:       "discover",
		DeviceID:   st.DeviceID,
		DeviceName: st.DeviceName,
		Version:    protocol.Version,
		Timestamp:  time.Now().Unix(),
	}
	probeBytes, _ := json.Marshal(probe)

	sendProbes := func() {
		targets := []string{
			fmt.Sprintf("255.255.255.255:%d", udpPort),
			fmt.Sprintf("%s:%d", protocol.MulticastGroup, udpPort),
		}
		seen := map[string]bool{}
		for _, iface := range protocol.LocalIPv4Interfaces() {
			if iface.Broadcast != nil {
				targets = append(targets, fmt.Sprintf("%s:%d", iface.Broadcast.String(), udpPort))
			}
		}
		// Include loopback for local dev/testing
		targets = append(targets, fmt.Sprintf("127.0.0.1:%d", udpPort))
		for _, t := range targets {
			if seen[t] {
				continue
			}
			seen[t] = true
			if raddr, err := net.ResolveUDPAddr("udp4", t); err == nil {
				_, _ = conn.WriteToUDP(probeBytes, raddr)
			}
		}
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}

	found := map[string]DiscoveredServer{}
	var ordered []DiscoveredServer
	addServer := func(s DiscoveredServer) bool {
		key := s.ServerID
		if key == "" {
			key = fmt.Sprintf("%s:%d", s.Host, s.HTTPPort)
		}
		if _, exists := found[key]; !exists {
			found[key] = s
			ordered = append(ordered, s)
		}
		// Return early if we matched previously paired PC or found an auto-pair server after brief collect
		if st.ServerID != "" && s.ServerID == st.ServerID {
			return true
		}
		return false
	}

	// Reader goroutine for unicast UDP replies
	replyCh := make(chan DiscoveredServer, 8)
	go func() {
		buf := make([]byte, 4096)
		for {
			_ = conn.SetReadDeadline(deadline)
			n, remote, err := conn.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if srv, ok := parseAnnounce(buf[:n], remote); ok {
				select {
				case replyCh <- srv:
				default:
				}
			}
		}
	}()

	sendProbes()
	ticker := time.NewTicker(450 * time.Millisecond)
	defer ticker.Stop()

	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()

	// Once we have at least one candidate (and no preferred server_id match), wait 250ms for any closer match then return.
	var graceTimer *time.Timer
	var graceCh <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			return ordered, ctx.Err()
		case <-timer.C:
			return ordered, nil
		case <-graceCh:
			return ordered, nil
		case <-ticker.C:
			sendProbes()
		case srv := <-replyCh:
			if addServer(srv) {
				return ordered, nil
			}
			if graceTimer == nil {
				graceTimer = time.NewTimer(250 * time.Millisecond)
				graceCh = graceTimer.C
			}
		case srv := <-mcastCh:
			if addServer(srv) {
				return ordered, nil
			}
			if graceTimer == nil {
				graceTimer = time.NewTimer(250 * time.Millisecond)
				graceCh = graceTimer.C
			}
		}
	}
}

func listenMulticastBeacons(udpPort int, out chan<- DiscoveredServer, stop <-chan struct{}) {
	addr, err := net.ResolveUDPAddr("udp4", fmt.Sprintf("%s:%d", protocol.MulticastGroup, udpPort))
	if err != nil {
		return
	}
	conn, err := net.ListenMulticastUDP("udp4", nil, addr)
	if err != nil {
		return
	}
	defer conn.Close()

	go func() {
		<-stop
		_ = conn.Close()
	}()

	buf := make([]byte, 4096)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if srv, ok := parseAnnounce(buf[:n], remote); ok {
			select {
			case out <- srv:
			default:
			}
		}
	}
}

func parseAnnounce(data []byte, remote *net.UDPAddr) (DiscoveredServer, bool) {
	var pkt protocol.DiscoveryPacket
	if err := json.Unmarshal(data, &pkt); err != nil {
		return DiscoveredServer{}, false
	}
	if pkt.Magic != protocol.DiscoveryMagic || pkt.Type != "announce" || pkt.HTTPPort <= 0 {
		return DiscoveredServer{}, false
	}
	host := strings.TrimSpace(pkt.Host)
	if host == "" && remote != nil && remote.IP != nil {
		host = remote.IP.String()
	}
	// If remote IP is a real non-loopback LAN IP and announced host differs or is empty, prefer remote IP when reachable
	if remote != nil && remote.IP != nil && !remote.IP.IsLoopback() && host == "" {
		host = remote.IP.String()
	}
	if host == "" {
		return DiscoveredServer{}, false
	}
	return DiscoveredServer{
		ServerID:   pkt.ServerID,
		ServerName: pkt.ServerName,
		Host:       host,
		HTTPPort:   pkt.HTTPPort,
		AutoPair:   pkt.AutoPair,
		RequirePIN: pkt.RequirePIN,
		Version:    pkt.Version,
	}, true
}

func pingPC(ctx context.Context, host string, port int, token string) bool {
	client := &http.Client{Timeout: 1500 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://%s:%d/api/ping", host, port), nil)
	if err != nil {
		return false
	}
	if token != "" {
		req.Header.Set("X-QA-Token", token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

// pairWithPC pairs with a specific PC host:port (automatically if auto_pair is enabled, or with PIN).
func pairWithPC(ctx context.Context, st *PairState, host string, port int, pin string) (*protocol.PairResponse, error) {
	if port <= 0 {
		port = protocol.DefaultHTTPPort
	}
	reqBody := protocol.PairRequest{
		DeviceID:       st.DeviceID,
		DeviceName:     st.DeviceName,
		AndroidVersion: st.AndroidVersion,
		AppVersion:     protocol.Version,
		PhoneIP:        protocol.PickBestLocalIPForPeer(net.ParseIP(host)),
		CallbackPort:   st.CallbackPort,
		PIN:            pin,
		ExistingToken:  st.Token,
	}
	raw, _ := json.Marshal(reqBody)
	client := &http.Client{Timeout: 4 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("http://%s:%d/api/pair", host, port), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var pr protocol.PairResponse
	if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
		return nil, fmt.Errorf("invalid pair response (HTTP %d): %w", resp.StatusCode, err)
	}
	if !pr.Paired {
		msg := pr.Message
		if msg == "" {
			msg = fmt.Sprintf("配对未通过 (HTTP %d)", resp.StatusCode)
		}
		return &pr, errors.New(msg)
	}

	st.ServerID = pr.ServerID
	st.ServerName = pr.ServerName
	st.Host = host
	st.Port = port
	st.Token = pr.Token
	st.PairedAt = time.Now().Unix()
	_ = savePairState(st)
	return &pr, nil
}

// ensurePaired verifies the current PC connection or automatically discovers & pairs on LAN.
func ensurePaired(ctx context.Context, st *PairState, timeout time.Duration) error {
	if st.IsPaired() && pingPC(ctx, st.Host, st.Port, st.Token) {
		return nil
	}
	servers, err := discoverLAN(ctx, st, timeout)
	if err != nil && len(servers) == 0 {
		return err
	}
	if len(servers) == 0 {
		return errors.New("未在局域网内发现 QuickAgent 电脑端，请确认电脑端已启动且在同一 Wi-Fi")
	}

	// Prefer previously paired server_id first
	var ordered []DiscoveredServer
	for _, s := range servers {
		if st.ServerID != "" && s.ServerID == st.ServerID {
			ordered = append(ordered, s)
		}
	}
	for _, s := range servers {
		if st.ServerID == "" || s.ServerID != st.ServerID {
			ordered = append(ordered, s)
		}
	}

	var lastErr error
	for _, srv := range ordered {
		_, err := pairWithPC(ctx, st, srv.Host, srv.HTTPPort, "")
		if err == nil {
			return nil
		}
		lastErr = err
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("局域网配对失败")
}
