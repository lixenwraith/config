package config

import (
	"bytes"
	"math/rand/v2"
	"net"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// netTexts are addresses and networks at the edges of what net takes
var netTexts = []string{
	"", "1.2.3.4", "1.2.3.4/0", "1.2.3.4/32", "1.2.3.4/33", "1.2.3.4/032", "1.2.3.4/-1", "1.2.3.4/+1", "1.2.3.4/",
	"/8", "1.2.3/8", "1.2.3.4.5/8", "1.2.3.4.5.6", "::1.2.3.4.5.6", "01.2.3.4/8", "1.2.3.04", "1.2.3.00", "0.0.0.0/0", "256.1.1.1", "1.2.3.255/31",
	"1..2.3", ".1.2.3", "1.2.3.", "1.2.3.4/8/8", "1.2.3.4//8", " 1.2.3.4", "1.2.3.4 ", "1.2.3.4/8 ", "1.2.3.4/ 8",
	"1.2.3.4/00000000000000000000000000000000000000008", "1.2.3.4/99999999999999999999", "1.2.3.4/16777215",
	"1.2.3.4/16777216", "255.255.255.255/32", "192.168.4.7/22", "0x1.2.3.4", "1.2.3.4e/8", "1.2.3.4\x00", "1.2.3.4/٣",
	"１.2.3.4", "1.2.3.4%eth0", "%eth0", "1e3", "1234",
	"::", "::/0", "::/128", "::/129", "::1", "1::", "1::/64", ":", ":::", "1:::2", "1::2::3", "::1::", "1:", ":1",
	"1:2:3:4:5:6:7:8", "1:2:3:4:5:6:7:8:9", "1:2:3:4:5:6:7", "1:2:3:4:5:6:7::", "::2:3:4:5:6:7:8", "1::3:4:5:6:7:8",
	"1:2:3:4:5:6:7:8::", "::1:2:3:4:5:6:7:8", "1::2:3:4:5:6:7:8", "12345::", "fffff::", "FFFF::ffff", "0000::0000",
	"00000::", "g::", "1:2:3:4:5:6:7:8/64", "2001:db8::/32", "2001:DB8::1/127", "2001:db8::/032", "fe80::1%eth0/64",
	"1::%eth0", "::%eth0", "1:2:3:4:5:6:7:8%", "1::%", "::ffff:1.2.3.4", "::ffff:1.2.3.4/96", "::ffff:1.2.3.4/104",
	"::ffff:1.2.3.4/32", "::ffff:0:0/96", "::1.2.3.4", "::1.2.3", "::1.2.3.4.5", "::01.2.3.4", "::1.02.3.4", "::1.2.3.256",
	"1:2:3:4:5:6:1.2.3.4", "1:2:3:4:5:6:7:1.2.3.4", "1:2:3:4:5:1.2.3.4", "1:2:3:4:5::1.2.3.4", "1::1.2.3.4:5",
	"1:2:3:4:5:6:7::1.2.3.4", "::ffff:1.2.3.4%eth0", "::a.2.3.4", "::1a.2.3.4", "::1.2.3.4/", "1.2.3.4:5", "[::1]", "::/",
	"ffff:ffff:ffff:ffff:ffff:ffff:255.255.255.255/128", "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff/128", "::/00000128",
}

// checkNetText holds config's reading of s to net's: the same refusals, the
// same bytes, the same values of net's own types through a decode, and the
// text net writes for them
func checkNetText(t testing.TB, s string) {
	t.Helper()
	want := net.ParseIP(s)
	parsed, _ := netip.ParseAddr(s)
	if ip, v4, ok := parseIP(s); ok != (want != nil) || ok && (!bytes.Equal(ip[:], want) || v4 != parsed.Is4()) {
		t.Fatalf("parseIP(%q) = %v, IPv4 %v, %v; net.ParseIP gives %v", s, ip, v4, ok, want)
	}
	_, network, err := net.ParseCIDR(s)
	if ip, mask, ok := parseCIDR(s); ok != (err == nil) || ok && !reflect.DeepEqual(net.IPNet{IP: ip, Mask: mask}, *network) {
		t.Fatalf("parseCIDR(%q) = %v, %v, %v; net.ParseCIDR gives %v, %v", s, ip, mask, ok, network, err)
	}
	var got struct {
		IP  net.IP     `toml:"ip"`
		Net *net.IPNet `toml:"net"`
	}
	if err := ScanMap(map[string]any{"ip": s}, &got); (err == nil) != (want != nil) || !reflect.DeepEqual(got.IP, want) {
		t.Fatalf("an address of %q: %v, %v; net.ParseIP gives %v", s, got.IP, err, want)
	}
	if network != nil && len(s) > MaxCIDRLength {
		network = nil // config's own bound, which no network but one with zeros before its length passes
	}
	if err := ScanMap(map[string]any{"net": s}, &got); (err == nil) != (network != nil) || !reflect.DeepEqual(got.Net, network) {
		t.Fatalf("a network of %q: %v, %v; net.ParseCIDR gives %v", s, got.Net, err, network)
	}
	for value, text := range map[any]string{&got.IP: want.String(), got.Net: network.String()} {
		if written, err := fileValue(reflect.ValueOf(value), 0); err != nil || text == "<nil>" && written != nil || text != "<nil>" && written != text {
			t.Fatalf("%q written as %v, %v; net writes %s", s, written, err, text)
		}
	}
}

// netText makes an address or a network as net writes one, in each of its
// forms, or text of their letters, then some of them mistyped
func netText(r *rand.Rand) string {
	var raw [16]byte
	for i := range raw {
		raw[i] = byte(r.Uint32()) & [...]byte{0xff, 0x0f, 0, 0}[r.IntN(4)]
	}
	addr, v4 := netip.AddrFrom16(raw), netip.AddrFrom4([4]byte(raw[:4])).String()
	const letters = "0123456789abcdefABCDEF::::....//%g -+x"
	var text string
	switch r.IntN(7) {
	case 0:
		text = addr.String()
	case 1:
		text = addr.StringExpanded()
	case 2:
		text = strings.ToUpper(addr.String())
	case 3:
		text = v4
	case 4:
		text = []string{"::ffff:", "::", "1:2:3:4:5:6:", "1::", "1:2:3:4:5:6:7:"}[r.IntN(5)] + v4
	case 5:
		text, _, _ = strings.Cut(addr.StringExpanded(), ":0000")
	default:
		for range r.IntN(12) {
			text += string(letters[r.IntN(len(letters))])
		}
	}
	switch r.IntN(8) {
	case 0:
	case 1:
		text += "/" + strings.Repeat("0", r.IntN(3)) + strconv.Itoa(r.IntN(140))
	case 2:
		text += "/"
	default:
		text += "/" + strconv.Itoa(r.IntN([...]int{36, 140}[r.IntN(2)]))
	}
	for r.IntN(2) == 0 && text != "" {
		switch i := r.IntN(len(text)); r.IntN(3) {
		case 0:
			text = text[:i] + text[i+1:]
		case 1:
			text = text[:i] + string(letters[r.IntN(len(letters))]) + text[i:]
		default:
			text = text[:i] + string(letters[r.IntN(len(letters))]) + text[i+1:]
		}
	}
	return text
}

// An address's and a network's text is read as net.ParseIP and net.ParseCIDR
// read it, which config no longer calls: the edges, then generated text
func TestNetTextIsReadAsNetReadsIt(t *testing.T) {
	for _, s := range netTexts {
		checkNetText(t, s)
	}
	r, taken := rand.New(rand.NewPCG(1, 2)), 0
	for range 100000 {
		s := netText(r)
		if checkNetText(t, s); net.ParseIP(s) != nil {
			taken++
		} else if _, _, err := net.ParseCIDR(s); err == nil {
			taken++
		}
	}
	if taken < 25000 {
		t.Errorf("net takes %d of the generated texts: too few to hold the reading to", taken)
	}
}

// A copy judges an address's and a network's bytes as net's methods did, and
// tells net's types by their package: a program's own IP is a list of bytes
func TestNetValuesAreJudgedAsNetJudges(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	lengths := []int{0, 1, 3, 4, 5, 12, 15, 16, 17}
	for _, n := range lengths {
		ip := make(net.IP, n)
		_, err := copyValue(ip)
		if want := n == 0 || ip.To16() != nil; ipValue(ip) != want || (err == nil) != want || !want && err.Error() != "invalid IP value" {
			t.Errorf("an address of %d bytes: %v, %v, want %v", n, ipValue(ip), err, want)
		}
	}
	judged := 0
	for _, ipLen := range lengths {
		for _, maskLen := range lengths {
			for ones := -2; ones <= maskLen*8; ones++ {
				network := net.IPNet{IP: make(net.IP, ipLen), Mask: make(net.IPMask, maskLen)}
				for i := range network.IP {
					network.IP[i] = byte(r.Uint32())
				}
				if prefix := r.IntN(3); ipLen == 16 && prefix > 0 {
					copy(network.IP, "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\xff\xff"[:8+2*prefix])
				}
				for i := range network.Mask {
					network.Mask[i] = ^byte(0xff >> min(max(ones-i*8, 0), 8))
				}
				if ones < 0 && maskLen > 0 {
					network.Mask[r.IntN(maskLen)] ^= 1 << r.IntN(8) // ones, then one bit out of place
				}
				_, bits := network.Mask.Size()
				want := len(network.IP) == 0 && len(network.Mask) == 0 ||
					network.IP.To16() != nil && bits != 0 && (bits != 32 || network.IP.To4() != nil)
				_, err := copyValue(network)
				if netValue(network.IP, network.Mask) != want || (err == nil) != want || !want && err.Error() != "invalid CIDR value" {
					t.Fatalf("%v with the mask %v: %v, %v, want %v", []byte(network.IP), network.Mask, netValue(network.IP, network.Mask), err, want)
				}
				if want {
					judged++
				}
			}
		}
	}
	if judged < 100 {
		t.Errorf("net takes %d of the networks: too few to hold the judgment to", judged)
	}
	type IP []byte
	type IPNet struct{ IP, Mask []byte }
	if atomicType(reflect.TypeFor[IP]()) || atomicType(reflect.TypeFor[IPNet]()) || !atomicType(reflect.TypeFor[net.IP]()) || !atomicType(reflect.TypeFor[*net.IPNet]()) {
		t.Error("an address or a network is told by net's name alone")
	}
}
