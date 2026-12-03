// O11: the macOS counter parser (K08 in docs/TESTING.md). It has no build
// tag, so it runs on Linux CI too.

package netio

import (
	"reflect"
	"testing"
)

// Laid out as macOS's `netstat -ibdnW` prints it: one line per address,
// counters on the <Link#N> line, Address blank for utun, `*` on a down
// interface, `-` for counters netstat leaves out.
const netstatOut = `Name       Mtu   Network       Address            Ipkts Ierrs     Ibytes    Opkts Oerrs     Obytes  Coll Drop
lo0        16384 <Link#1>                        869107     0  169411755   869107     0  169411755     0   0
lo0        16384 127           127.0.0.1         869107     -  169411755   869107     -  169411755     -   -
en0        1500  <Link#4>    a4:83:e7:0b:1c:2d 18446744073709551615 0 18446744073709551614 12 0 34 0 0
en0        1500  fe80::1%en0 fe80:4::1          9     -          9        9     -          9     -   -
en0        1500  192.168.1     192.168.1.20      9     -          9        9     -          9     -   -
utun0      1380  <Link#14>                            5     0        600        7     0        800     0   0
bridge0*   1500  <Link#9>    36:1a:2b:3c:4d:5e        -     -          -        -     -          -     -   -
en0        1500  <Link#4>    a4:83:e7:0b:1c:2d        1     0          1        1     0          1     0   0
ib0        2044  <Link#20>   80:00:00:48:fe:80        1     0        2x        3     0          4     0   0
en5        1500  <Link#21>   short
`

func TestK08ParseNetstat(t *testing.T) {
	got, bad := ParseNetstat([]byte(netstatOut), nil)
	want := []InterfaceStat{
		{Name: "en0", RxPackets: 1<<64 - 1, RxBytes: 1<<64 - 2, TxPackets: 12, TxBytes: 34},
		{Name: "utun0", RxPackets: 5, RxBytes: 600, TxPackets: 7, TxBytes: 800},
		{Name: "bridge0"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if bad != 2 {
		t.Errorf("bad lines %d, want 2 (ib0's 2x, en5's short line)", bad)
	}
	got, _ = ParseNetstat([]byte(netstatOut), []string{"ut"})
	if len(got) != 1 || got[0].Name != "utun0" {
		t.Errorf("include ut: %+v", got)
	}
	if got, bad := ParseNetstat([]byte("garbage\n"), nil); got != nil || bad == 0 {
		t.Errorf("no header: %+v, %d", got, bad)
	}
}
