package config

import (
	"reflect"
	"strings"
)

// netNamed reports net's type of that name, IP or IPNet. As net/url's they are
// told by name and written by their own methods, and their text is read here
// as net reads it: config imports no net, so a program with neither in its
// settings links none.
func netNamed(t reflect.Type, name string) bool {
	return t.PkgPath() == "net" && t.Name() == name
}

// parseIP is net.ParseIP: the sixteen bytes of the address s writes, an IPv4
// one mapped, and whether s writes IPv4. A zone is refused.
func parseIP(s string) (ip [16]byte, v4, ok bool) {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '.':
			ip[10], ip[11] = 0xff, 0xff
			return ip, true, parseQuad(s, ip[12:])
		case ':':
			return ip, false, parseGroups(s, &ip)
		}
	}
	return ip, false, false
}

// parseQuad reads four decimal fields with dots between, none above 255 or
// with a leading zero, into ip
func parseQuad(s string, ip []byte) bool {
	var value, digits, at int
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
			if digits == 1 && value == 0 {
				return false
			}
			if value, digits = value*10+int(c-'0'), digits+1; value > 255 {
				return false
			}
		case c == '.' && i > 0 && i < len(s)-1 && s[i-1] != '.' && at < 3:
			ip[at] = byte(value)
			value, digits, at = 0, 0, at+1
		default:
			return false
		}
	}
	ip[3] = byte(value)
	return at == 3
}

// parseGroups reads the groups of an IPv6 address into ip: up to four hex
// digits each with colons between, one :: for the groups of zeros it leaves
// out, and an IPv4 address for the last two
func parseGroups(s string, ip *[16]byte) bool {
	gap := -1 // where the :: stands in ip
	if strings.HasPrefix(s, "::") {
		if gap, s = 0, s[2:]; s == "" {
			return true
		}
	}
	n := 0
	for n < 16 {
		digits, group := 0, 0
		for ; digits < len(s); digits++ {
			c := s[digits]
			switch {
			case c >= '0' && c <= '9':
				c -= '0'
			case c >= 'a' && c <= 'f':
				c -= 'a' - 10
			case c >= 'A' && c <= 'F':
				c -= 'A' - 10
			default:
				c = 16
			}
			if c == 16 {
				break
			}
			if group = group<<4 | int(c); digits > 3 {
				return false
			}
		}
		if digits == 0 {
			return false
		}
		if digits < len(s) && s[digits] == '.' {
			if n > 12 || !parseQuad(s, ip[n:n+4]) {
				return false
			}
			s, n = "", n+4
			break
		}
		ip[n], ip[n+1] = byte(group>>8), byte(group)
		n += 2
		if s = s[digits:]; s == "" {
			break
		}
		if s[0] != ':' || len(s) == 1 {
			return false
		}
		if s = s[1:]; s[0] == ':' {
			if gap >= 0 {
				return false
			}
			if gap, s = n, s[1:]; s == "" {
				break
			}
		}
	}
	if s != "" || n == 16 && gap >= 0 || n < 16 && gap < 0 {
		return false
	}
	if n < 16 {
		copy(ip[gap+16-n:], ip[gap:n])
		clear(ip[gap : gap+16-n])
	}
	return true
}

// parseCIDR is net.ParseCIDR's network: the address under its mask, in four
// bytes where s writes IPv4, and the mask of the length s gives
func parseCIDR(s string) (ip, mask []byte, ok bool) {
	text, length, found := strings.Cut(s, "/")
	addr, v4, ok := parseIP(text)
	if !found || !ok || length == "" {
		return nil, nil, false
	}
	from, size, ones := 0, 16, 0
	if v4 {
		from, size = 12, 4
	}
	for i := 0; i < len(length); i++ {
		if c := length[i]; c < '0' || c > '9' {
			return nil, nil, false
		} else if ones = ones*10 + int(c-'0'); ones > size*8 {
			return nil, nil, false
		}
	}
	ip, mask = make([]byte, size), make([]byte, size)
	for i := range mask {
		mask[i] = ^byte(0xff >> min(ones, 8))
		ip[i] = addr[from+i] & mask[i]
		ones -= min(ones, 8)
	}
	return ip, mask, true
}

// ipValue reports the lengths net takes for an address: none, four or sixteen bytes
func ipValue(ip []byte) bool {
	return len(ip) == 0 || len(ip) == 4 || len(ip) == 16
}

// netValue reports a network net can write: no address and no mask, or an
// address, a mask of ones then zeros, and no IPv4 mask on an IPv6 address
func netValue(ip, mask []byte) bool {
	if len(ip) == 0 && len(mask) == 0 {
		return true
	}
	if len(ip) == 0 || !ipValue(ip) || len(mask) == 0 {
		return false
	}
	zero := false
	for _, b := range mask {
		for bit := byte(0x80); bit != 0; bit >>= 1 {
			if b&bit == 0 {
				zero = true
			} else if zero {
				return false
			}
		}
	}
	v4 := len(ip) == 4 || string(ip[:12]) == "\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\xff\xff"
	return len(mask) != 4 || v4
}
