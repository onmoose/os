// Package defaultgw reads the box's IPv4 default gateway, for the hosted
// box's shared ingress (ENVIRONMENT.md # Shared ingress, #685). The host
// proxy in front of a hosted box connects from that gateway, so Caddy
// accepts a PROXY protocol header from that one address and from no other.
//
// The gateway comes from DHCP: systemd-networkd puts the lease's router in
// the kernel's main routing table as the default route, and replaces it when
// the lease changes. This package reads that route from /proc/net/route, a
// stable kernel interface, and not networkd's lease file, which networkd
// marks as private data. So a box that moves to another host, or gets a new
// lease, reports the new gateway on the next read. Nothing is cached.
package defaultgw

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// DefaultPath is the kernel's IPv4 routing table.
const DefaultPath = "/proc/net/route"

// Route flags from <linux/route.h>.
const (
	rtfUp      = 0x0001
	rtfGateway = 0x0002
)

// Reader reads the default gateway from a /proc/net/route file.
type Reader struct {
	Path string
}

// New returns a Reader on the kernel's routing table.
func New() *Reader { return &Reader{Path: DefaultPath} }

// Gateway returns the IPv4 default gateway as a dotted quad, or "" when the
// box has no default route (no lease yet). With more than one default route
// it picks the one with the lowest metric, the one the kernel uses.
func (r *Reader) Gateway() (string, error) {
	f, err := os.Open(r.Path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return parse(f)
}

// parse reads the /proc/net/route format: a header line, then one route per
// line, whitespace separated, with Destination, Gateway and Mask as 8 hex
// digits in host byte order (little-endian on every box moose runs on).
func parse(rd io.Reader) (string, error) {
	sc := bufio.NewScanner(rd)
	if !sc.Scan() {
		return "", sc.Err()
	}
	best := ""
	bestMetric := -1
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 8 {
			continue
		}
		// Iface Destination Gateway Flags RefCnt Use Metric Mask ...
		if f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(f[3], 16, 32)
		if err != nil || flags&(rtfUp|rtfGateway) != rtfUp|rtfGateway {
			continue
		}
		metric, err := strconv.Atoi(f[6])
		if err != nil {
			continue
		}
		gw, err := hexIPv4(f[2])
		if err != nil {
			return "", fmt.Errorf("defaultgw: route via %s: %w", f[0], err)
		}
		if bestMetric < 0 || metric < bestMetric {
			best, bestMetric = gw, metric
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	return best, nil
}

// hexIPv4 turns /proc/net/route's little-endian hex address into a dotted
// quad: "0101A8C0" is 192.168.1.1.
func hexIPv4(s string) (string, error) {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return "", fmt.Errorf("bad address %q", s)
	}
	var a [4]byte
	binary.BigEndian.PutUint32(a[:], binary.LittleEndian.Uint32(b))
	addr := netip.AddrFrom4(a)
	if addr.IsUnspecified() {
		return "", fmt.Errorf("bad address %q", s)
	}
	return addr.String(), nil
}
