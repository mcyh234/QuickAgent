package discovery

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"time"

	"quickagent/internal/protocol"
)

// SettingsProvider returns current PC pairing metadata for UDP discovery replies.
type SettingsProvider func() protocol.PCSettings

// Service runs LAN UDP discovery (probe responder + periodic subnet/multicast beacons).
type Service struct {
	udpPort   int
	httpPort  int
	getConfig SettingsProvider
	conn      *net.UDPConn
}

func NewService(udpPort, httpPort int, getConfig SettingsProvider) *Service {
	if udpPort <= 0 {
		udpPort = protocol.DefaultUDPPort
	}
	return &Service{
		udpPort:   udpPort,
		httpPort:  httpPort,
		getConfig: getConfig,
	}
}

func (s *Service) Start(ctx context.Context) error {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: s.udpPort})
	if err != nil {
		return fmt.Errorf("listen UDP :%d failed: %w", s.udpPort, err)
	}
	s.conn = conn

	go func() {
		<-ctx.Done()
		_ = conn.Close()
	}()

	go s.serveLoop(ctx, conn)
	go s.beaconLoop(ctx, conn)
	return nil
}

func (s *Service) buildAnnounce(host string) []byte {
	cfg := s.getConfig()
	pkt := protocol.DiscoveryPacket{
		Magic:      protocol.DiscoveryMagic,
		Type:       "announce",
		ServerID:   cfg.ServerID,
		ServerName: cfg.ServerName,
		Host:       host,
		HTTPPort:   s.httpPort,
		AutoPair:   cfg.AutoPair,
		RequirePIN: cfg.RequirePIN,
		Version:    protocol.Version,
		Timestamp:  time.Now().Unix(),
	}
	b, _ := json.Marshal(pkt)
	return b
}

func (s *Service) serveLoop(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		n, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			continue
		}
		var pkt protocol.DiscoveryPacket
		if err := json.Unmarshal(buf[:n], &pkt); err != nil {
			continue
		}
		if pkt.Magic != protocol.DiscoveryMagic || pkt.Type != "discover" {
			continue
		}
		host := protocol.PickBestLocalIPForPeer(remote.IP)
		if remote.IP.IsLoopback() {
			host = "127.0.0.1"
		}
		reply := s.buildAnnounce(host)
		if _, err := conn.WriteToUDP(reply, remote); err != nil {
			log.Printf("[discovery] reply to %s failed: %v", remote, err)
		}
	}
}

func (s *Service) beaconLoop(ctx context.Context, conn *net.UDPConn) {
	sendBeacons := func() {
		ifaces := protocol.LocalIPv4Interfaces()
		seen := map[string]bool{}
		for _, iface := range ifaces {
			if iface.Broadcast == nil {
				continue
			}
			target := fmt.Sprintf("%s:%d", iface.Broadcast.String(), s.udpPort)
			if seen[target] {
				continue
			}
			seen[target] = true
			if raddr, err := net.ResolveUDPAddr("udp4", target); err == nil {
				_, _ = conn.WriteToUDP(s.buildAnnounce(iface.IP.String()), raddr)
			}
		}
		if len(ifaces) > 0 {
			maddr, err := net.ResolveUDPAddr("udp4", fmt.Sprintf("%s:%d", protocol.MulticastGroup, s.udpPort))
			if err == nil {
				_, _ = conn.WriteToUDP(s.buildAnnounce(ifaces[0].IP.String()), maddr)
			}
		}
	}

	sendBeacons()
	ticker := time.NewTicker(2500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sendBeacons()
		}
	}
}
