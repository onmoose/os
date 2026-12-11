package defaultgw

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const header = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"

func TestParse(t *testing.T) {
	cases := []struct {
		name  string
		table string
		want  string
	}{
		{
			name: "a hosted box: one DHCP default route, Docker bridges beside it",
			table: header +
				"eth0\t00000000\t01474B0A\t0003\t0\t0\t1024\t00000000\t0\t0\t0\n" +
				"eth0\t00474B0A\t00000000\t0001\t0\t0\t1024\t00FFFFFF\t0\t0\t0\n" +
				"docker0\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n" +
				"br-1a2b\t000012AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0\n",
			want: "10.75.71.1",
		},
		{
			name:  "no default route yet",
			table: header + "eth0\t0002000A\t00000000\t0001\t0\t0\t0\t00FFFFFF\t0\t0\t0\n",
			want:  "",
		},
		{
			name:  "empty table",
			table: header,
			want:  "",
		},
		{
			name: "the lowest metric wins",
			table: header +
				"eth1\t00000000\t0101A8C0\t0003\t0\t0\t600\t00000000\t0\t0\t0\n" +
				"eth0\t00000000\t0202000A\t0003\t0\t0\t100\t00000000\t0\t0\t0\n",
			want: "10.0.2.2",
		},
		{
			name: "a route that is down or has no gateway is skipped",
			table: header +
				"eth0\t00000000\t0101A8C0\t0002\t0\t0\t0\t00000000\t0\t0\t0\n" +
				"eth1\t00000000\t00000000\t0001\t0\t0\t0\t00000000\t0\t0\t0\n" +
				"eth2\t00000000\t0202000A\t0003\t0\t0\t50\t00000000\t0\t0\t0\n",
			want: "10.0.2.2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parse(strings.NewReader(tc.table))
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("gateway = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseBadAddress(t *testing.T) {
	_, err := parse(strings.NewReader(header + "eth0\t00000000\tZZ\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"))
	if err == nil {
		t.Fatal("want an error for an address that is not hex")
	}
}

func TestReaderReadsFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "route")
	if err := os.WriteFile(p, []byte(header+"eth0\t00000000\t0202000A\t0003\t0\t0\t0\t00000000\t0\t0\t0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := (&Reader{Path: p}).Gateway()
	if err != nil || got != "10.0.2.2" {
		t.Fatalf("Gateway() = %q, %v; want 10.0.2.2", got, err)
	}
	if _, err := (&Reader{Path: filepath.Join(t.TempDir(), "missing")}).Gateway(); err == nil {
		t.Fatal("want an error for a missing file")
	}
}

// TestReadsThisMachine runs the parser on the real table where there is one,
// so a format change in the kernel would show up here.
func TestReadsThisMachine(t *testing.T) {
	if _, err := os.Stat(DefaultPath); err != nil {
		t.Skip("no /proc/net/route on this OS")
	}
	if _, err := New().Gateway(); err != nil {
		t.Fatalf("Gateway() on %s: %v", DefaultPath, err)
	}
}
