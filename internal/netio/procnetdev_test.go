// Added in the AI-Century fork: unit tests for the /proc/net/dev parser
// (docs/CONTRACT.md §1). The same cases run against the Rust collector
// through the conformance scenarios in conformance/.

package netio

import (
	"strings"
	"testing"
)

const hdr = "Inter-|   Receive                                                |  Transmit\n" +
	" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"

func line(name string, rxB, rxP, txB, txP string) string {
	return "  " + name + ": " + rxB + " " + rxP + " 0 0 0 0 0 0 " + txB + " " + txP + " 0 0 0 0 0 0\n"
}

func TestParseProcNetDev(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		include   []string
		want      []string // name=rxB/rxP/txB/txP
		malformed int
	}{
		{"real layout, lo dropped", line("lo", "5", "1", "5", "1") + line("eth0", "100", "2", "300", "4"), nil, []string{"eth0=100/2/300/4"}, 0},
		{"lo0 dropped", line("lo0", "5", "1", "5", "1") + line("en0", "1", "2", "3", "4"), nil, []string{"en0=1/2/3/4"}, 0},
		{"counter touching the colon", "eth0:123 4 0 0 0 0 0 0 5 6 0 0 0 0 0 0\n", nil, []string{"eth0=123/4/5/6"}, 0},
		{"no colon", "garbage line here\n" + line("eth0", "1", "2", "3", "4"), nil, []string{"eth0=1/2/3/4"}, 1},
		{"empty name", "   : 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n", nil, nil, 1},
		{"name of 16 bytes", line("abcdefghijklmnop", "1", "2", "3", "4"), nil, nil, 1},
		{"name of 15 bytes", line("abcdefghijklmno", "1", "2", "3", "4"), nil, []string{"abcdefghijklmno=1/2/3/4"}, 0},
		{"tabs, CR, VT, FF", "eth0:\t1\t2 0 0 0 0 0 0\v3\f4 0 0 0 0 0 0\r\n", nil, []string{"eth0=1/2/3/4"}, 0},
		{"17 fields", "eth0: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0 99\n", nil, []string{"eth0=1/2/3/4"}, 0},
		{"12 fields (panics gopsutil)", "eth0: 1 2 0 0 0 0 0 0 3 4 0 0\n" + line("eth1", "1", "2", "3", "4"), nil, []string{"eth1=1/2/3/4"}, 1},
		{"unterminated last line", line("eth0", "1", "2", "3", "4") + "  eth1: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 1234", nil, []string{"eth0=1/2/3/4"}, 1},
		{"negative", line("eth0", "-5", "2", "3", "4"), nil, nil, 1},
		{"plus sign", line("eth0", "+5", "2", "3", "4"), nil, nil, 1},
		{"hex", line("eth0", "0x10", "2", "3", "4"), nil, nil, 1},
		{"underscore", line("eth0", "1_000", "2", "3", "4"), nil, nil, 1},
		{"exponent", line("eth0", "1e3", "2", "3", "4"), nil, nil, 1},
		{"2^64 overflows", line("eth0", "18446744073709551616", "2", "3", "4"), nil, nil, 1},
		{"2^64-1 and leading zeros", line("eth0", "18446744073709551615", "0000123", "3", "4"), nil, []string{"eth0=18446744073709551615/123/3/4"}, 0},
		{"include filter", line("eth0", "1", "1", "1", "1") + line("docker0", "1", "1", "1", "1") + line("ib0", "2", "2", "2", "2") + line("ens5", "3", "3", "3", "3"),
			[]string{"eth", "ib"}, []string{"eth0=1/1/1/1", "ib0=2/2/2/2"}, 0},
		{"duplicate name", line("eth0", "1", "1", "1", "1") + line("eth0", "9", "9", "9", "9"), nil, []string{"eth0=1/1/1/1"}, 1},
		{"blank lines", "\n" + line("eth0", "1", "1", "1", "1") + "   \n", nil, []string{"eth0=1/1/1/1"}, 0},
		{"header only", "", nil, nil, 0},
		{"bad field outside the four we keep", "eth0: 1 2 x 0 0 0 0 0 3 4 0 0 0 0 0 0\n", nil, nil, 1},
		{"name with colon-free odd bytes", line("we\"ird\\", "1", "2", "3", "4"), nil, []string{"we\"ird\\=1/2/3/4"}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, bad := ParseProcNetDev([]byte(hdr+tt.body), tt.include)
			var names []string
			for _, s := range got {
				names = append(names, s.Name+"="+u(s.RxBytes)+"/"+u(s.RxPackets)+"/"+u(s.TxBytes)+"/"+u(s.TxPackets))
			}
			if strings.Join(names, ",") != strings.Join(tt.want, ",") {
				t.Errorf("got %v, want %v", names, tt.want)
			}
			if bad != tt.malformed {
				t.Errorf("malformed = %d, want %d", bad, tt.malformed)
			}
		})
	}
}

func TestParseProcNetDevZeroBytesAndHeaderOnly(t *testing.T) {
	for _, in := range []string{"", "Inter-|\n", hdr} {
		got, bad := ParseProcNetDev([]byte(in), nil)
		if len(got) != 0 || bad != 0 {
			t.Errorf("%q: got %v, %d malformed; want nothing", in, got, bad)
		}
	}
}

func TestParseProcNetDevThousandInterfaces(t *testing.T) {
	var b strings.Builder
	b.WriteString(hdr)
	for i := 0; i < 1000; i++ {
		b.WriteString(line("veth"+u(uint64(i)), u(uint64(i)), "1", "2", "3"))
	}
	got, bad := ParseProcNetDev([]byte(b.String()), nil)
	if len(got) != 1000 || bad != 0 {
		t.Fatalf("got %d interfaces, %d malformed", len(got), bad)
	}
	for i, s := range got {
		if s.Name != "veth"+u(uint64(i)) || s.RxBytes != uint64(i) {
			t.Fatalf("interface %d = %+v, file order not kept", i, s)
		}
	}
}

func u(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}
