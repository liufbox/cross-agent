package lan

import "testing"

func TestIsPrivateOrLoopbackHost(t *testing.T) {
	cases := []struct {
		addr          string
		allowLoopback bool
		want          bool
	}{
		{"10.0.0.1", false, true},
		{"10.255.255.254:8443", false, true},
		{"172.16.0.1:443", false, true},
		{"172.31.255.254", false, true},
		{"172.15.255.255", false, false},
		{"172.32.0.0", false, false},
		{"192.168.0.1:8080", false, true},
		{"192.168.255.255", false, true},
		{"127.0.0.1", false, false},
		{"127.0.0.1:8443", false, false},
		{"127.0.0.1", true, true},
		{"127.0.0.1:8443", true, true},
		{"127.0.0.2", true, false},
		{"8.8.8.8:8443", true, false},
		{"203.0.113.5", false, false},
		{"169.254.1.1", false, false},
		{"100.64.0.1", false, false},
		{"192.168.1.1:0", false, false},
		{"192.168.1.1:70000", false, false},
		{"192.168.1.1:abc", false, false},
		{"010.0.0.1", false, false},
		{"10.0.0.1 ", false, false},
		{"", true, false},
	}
	for _, tc := range cases {
		if got := IsPrivateOrLoopbackHost(tc.addr, tc.allowLoopback); got != tc.want {
			t.Errorf("IsPrivateOrLoopbackHost(%q, %v) = %v, want %v", tc.addr, tc.allowLoopback, got, tc.want)
		}
	}
}

func TestLocalPrivateIPv4s(t *testing.T) {
	ips, err := LocalPrivateIPv4s()
	if err != nil {
		t.Fatalf("LocalPrivateIPv4s: %v", err)
	}
	for i, ip := range ips {
		if !IsPrivateOrLoopbackHost(ip, false) {
			t.Fatalf("LocalPrivateIPv4s returned non-RFC1918 IP %q", ip)
		}
		if i > 0 && ips[i-1] >= ip {
			t.Fatalf("LocalPrivateIPv4s not strictly sorted/deduplicated: %v", ips)
		}
	}
}
