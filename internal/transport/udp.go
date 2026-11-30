// Package transport provides byte-stream links to a RadioFoundry radio's host port:
// a serial (COM) port, or the UDP 3334 stream a radio in USB network mode answers on.
package transport

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// UDP is the radio's serial byte stream over UDP (RadioFoundry usb-network.md 1): datagrams to the
// radio's address, port 3334, carry the same bytes as the serial port; replies come back to our socket.
type UDP struct {
	conn    *net.UDPConn
	radio   *net.UDPAddr
	pending []byte
	name    string
}

// OpenUDP opens a stream to host[:port] (default port 3334).
func OpenUDP(addr string) (*UDP, error) {
	host, port := addr, 3334
	if h, p, err := net.SplitHostPort(addr); err == nil {
		host = h
		if n, err := strconv.Atoi(p); err == nil {
			port = n
		}
	}
	ra, err := net.ResolveUDPAddr("udp4", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	// Bound before the first send: Windows refuses recvfrom on an unbound socket.
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		return nil, err
	}
	return &UDP{conn: conn, radio: ra, name: fmt.Sprintf("udp:%s", ra)}, nil
}

func (u *UDP) Name() string { return u.name }

// Radio returns the radio's address.
func (u *UDP) Radio() *net.UDPAddr { return u.radio }

func (u *UDP) Write(b []byte) (int, error) { return u.conn.WriteToUDP(b, u.radio) }

func (u *UDP) Read(b []byte) (int, error) {
	if len(u.pending) == 0 {
		u.pull(50 * time.Millisecond)
	}
	n := copy(b, u.pending)
	u.pending = u.pending[n:]
	return n, nil
}

func (u *UDP) pull(wait time.Duration) {
	buf := make([]byte, 2048)
	_ = u.conn.SetReadDeadline(time.Now().Add(wait))
	for {
		n, src, err := u.conn.ReadFromUDP(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				return
			}
			// Windows reports an earlier datagram's ICMP port unreachable as a read error: ignore it.
			if strings.Contains(err.Error(), "forcibly closed") || strings.Contains(err.Error(), "refused") {
				return
			}
			return
		}
		if src.IP.Equal(u.radio.IP) {
			u.pending = append(u.pending, buf[:n]...)
		}
		_ = u.conn.SetReadDeadline(time.Now().Add(2 * time.Millisecond))
	}
}

// Drain discards anything waiting.
func (u *UDP) Drain() {
	u.pull(time.Millisecond)
	u.pending = u.pending[:0]
}

func (u *UDP) Close() error { return u.conn.Close() }

// RadioCandidates works out where a radio in USB network mode may be from this host's addresses:
// with individual addressing the host has 13.<DMR ID> and the radio 12.<DMR ID>; with a fixed link
// the radio is the host's address - 1 (usb-network.md 1, 5.3).
func RadioCandidates() []string {
	var out []string
	seen := map[string]bool{}
	add := func(ip net.IP) {
		s := ip.String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	ifaces, _ := net.Interfaces()
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := ifc.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil {
				continue
			}
			if ip4[0] == 13 {
				add(net.IPv4(12, ip4[1], ip4[2], ip4[3]))
			}
		}
	}
	// The default fixed link: the radio at 192.168.10.1 (debuglink RADIO op 27).
	add(net.IPv4(192, 168, 10, 1))
	return out
}
