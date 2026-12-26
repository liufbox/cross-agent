package lan

import (
	"net"
	"sort"
	"strings"
)

// LocalPrivateIPv4s returns sorted, deduplicated canonical RFC 1918 IPv4
// addresses assigned to active (up), non-loopback network interfaces.
func LocalPrivateIPv4s() ([]string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			var ip net.IP
			switch v := addr.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil {
				continue
			}
			if isRFC1918IPv4(ip4) {
				seen[ip4.String()] = struct{}{}
			}
		}
	}
	out := make([]string, 0, len(seen))
	for ip := range seen {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out, nil
}

// IsPrivateOrLoopbackHost reports whether addr (either host:port with a valid
// port 1..65535 or a bare IPv4 address) is a canonical RFC 1918 IPv4 address,
// or 127.0.0.1 when allowLoopback is true.
func IsPrivateOrLoopbackHost(addr string, allowLoopback bool) bool {
	if addr == "" || strings.TrimSpace(addr) != addr {
		return false
	}
	host := addr
	if h, portStr, err := net.SplitHostPort(addr); err == nil {
		if _, ok := parseStrictPort(portStr); !ok {
			return false
		}
		host = h
	} else if strings.Contains(addr, ":") {
		return false
	}
	if !canonicalIPv4(host) {
		return false
	}
	if allowLoopback && host == "127.0.0.1" {
		return true
	}
	ip4 := net.ParseIP(host).To4()
	return ip4 != nil && isRFC1918IPv4(ip4)
}

func isRFC1918IPv4(ip net.IP) bool {
	if len(ip) != net.IPv4len {
		return false
	}
	return ip[0] == 10 ||
		(ip[0] == 172 && ip[1] >= 16 && ip[1] <= 31) ||
		(ip[0] == 192 && ip[1] == 168)
}

func canonicalIPv4(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, part := range parts {
		if part == "" || len(part) > 3 {
			return false
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
		if len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && ip.String() == s
}
