package config

import (
	"errors"
	"flag"
	"fmt"
	"math"
	"math/rand/v2"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lixenwraith/toml"
)

func TestCheckedConversionsAndRollback(t *testing.T) {
	type limits struct {
		U uint64  `toml:"u"`
		I int64   `toml:"i"`
		B uint8   `toml:"b"`
		F float64 `toml:"f"`
	}
	initial := limits{1, 2, 3, 4}
	for _, input := range []map[string]any{
		{"u": "18446744073709551616"}, {"u": int64(-1)}, {"i": uint64(math.MaxUint64)},
		{"i": float64(0x1p63)}, {"u": float64(0x1p64)}, {"b": 256}, {"i": 1.5},
		{"f": uint64(1<<53) + 1}, {"f": math.NaN()}, {"f": "Inf"},
	} {
		got := initial
		if err := ScanMap(input, &got); err == nil || got != initial {
			t.Fatalf("accepted or published invalid %#v: %+v (%v)", input, got, err)
		}
	}
	var got limits
	if err := ScanMap(map[string]any{"u": "18446744073709551615", "i": int64(math.MinInt64), "b": 255}, &got); err != nil || got.U != math.MaxUint64 || got.I != math.MinInt64 || got.B != 255 {
		t.Fatalf("boundaries: %+v %v", got, err)
	}
	var array struct {
		Values [2]uint16 `toml:"values"`
	}
	if err := ScanMap(map[string]any{"values": []any{"1", "65535"}}, &array); err != nil || array.Values != [2]uint16{1, 65535} {
		t.Fatalf("array: %+v %v", array, err)
	}
}

func TestOwnedValuesAndSnapshots(t *testing.T) {
	type settings struct {
		Values map[string][]int `toml:"values"`
		Port   uint16           `toml:"port"`
	}
	target := settings{Values: map[string][]int{"a": {1}}, Port: 80}
	c, err := NewBuilder().WithTarget(&target).WithArgs(nil).Build()
	if err != nil {
		t.Fatal(err)
	}
	target.Values["a"][0] = 99
	first, err := c.AsStruct()
	if err != nil {
		t.Fatal(err)
	}
	if first.(*settings).Values["a"][0] != 1 {
		t.Fatal("target defaults alias internal values")
	}
	first.(*settings).Values["a"][0] = 88
	raw, _ := c.Get("values")
	raw.(map[string][]int)["a"][0] = 77
	source := map[string][]int{"a": {2}}
	if err := c.Set("values", source); err != nil {
		t.Fatal(err)
	}
	source["a"][0] = 66
	second, err := c.AsStruct()
	if err != nil {
		t.Fatal(err)
	}
	if second.(*settings).Values["a"][0] != 2 || first.(*settings).Values["a"][0] != 88 {
		t.Fatal("snapshot changed or input leaked")
	}
	clone := c.Clone()
	v, _ := clone.Get("values")
	v.(map[string][]int)["a"][0] = 44
	if err := clone.Set("values", map[string][]int{"a": {3}}); err != nil {
		t.Fatal(err)
	}
	third, _ := c.AsStruct()
	if third.(*settings).Values["a"][0] != 2 {
		t.Fatal("clone aliases original")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 40 {
				s, err := c.AsStruct()
				if err != nil {
					t.Error(err)
					return
				}
				s.(*settings).Values["a"][0]++
			}
		})
	}
	wg.Wait()
}

func TestAtomicValuesAndFileRoundTrip(t *testing.T) {
	type settings struct {
		IP      net.IP        `toml:"ip"`
		Network net.IPNet     `toml:"network"`
		URL     url.URL       `toml:"url"`
		Time    *time.Time    `toml:"time"`
		Delay   time.Duration `toml:"delay"`
	}
	_, network, _ := net.ParseCIDR("10.2.0.0/16")
	endpoint, _ := url.Parse("https://user:pass@example.com/path?q=x")
	stamp := time.Date(2026, 9, 28, 12, 0, 0, 123, time.UTC)
	initial := settings{net.ParseIP("::1"), *network, *endpoint, &stamp, 1500 * time.Millisecond}
	c := New()
	if err := c.RegisterStruct("", initial); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	next := New()
	if err := next.RegisterStruct("", settings{}); err != nil {
		t.Fatal(err)
	}
	if err := next.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	var got settings
	if err := next.Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, initial) {
		t.Fatalf("atomic roundtrip: %+v != %+v", got, initial)
	}
	for _, bad := range []any{net.IP{1}, net.IPNet{IP: net.IP{1}, Mask: net.IPMask{255}}, math.NaN(), make(chan int)} {
		if err := c.Register("bad", bad); err == nil {
			t.Fatalf("accepted %T", bad)
		}
	}
	cycle := map[string]any{}
	cycle["self"] = cycle
	if err := c.Register("cycle", cycle); err == nil {
		t.Fatal("accepted cycle")
	}
	var p any
	p = &p
	if err := decodeConfig(p, new(int)); err == nil {
		t.Fatal("accepted cyclic pointer")
	}
}

func TestSourceReplacementIsTransactional(t *testing.T) {
	c := New()
	_ = c.Register("port", uint16(80))
	_ = c.Register("name", "default")
	if err := c.LoadCLI([]string{"--port=8080", "--name=old"}); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadCLI([]string{"--name=new", "--port=65536"}); err == nil {
		t.Fatal("accepted overflow")
	}
	if v, _ := c.Get("name"); v != "old" {
		t.Fatal("partially published CLI")
	}
	if err := c.LoadCLI([]string{"--port=90", "--", "--name=ignored"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := c.Get("name"); v != "default" {
		t.Fatal("stale CLI value")
	}
	t.Setenv("AUDIT_PORT", "100")
	if err := c.LoadEnv("AUDIT_"); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv("AUDIT_PORT"); err != nil {
		t.Fatal(err)
	}
	if err := c.LoadEnv("AUDIT_"); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.GetSource("port", SourceEnv); ok {
		t.Fatal("removed environment variable retained")
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("port=100\nname=\"valid\""), 0600)
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, []byte("port=65536\nname=\"invalid\""), 0600)
	if err := c.LoadFile(path); err == nil {
		t.Fatal("accepted invalid file")
	}
	if v, _ := c.GetSource("name", SourceFile); v != "valid" {
		t.Fatal("partially published file")
	}
	if err := c.SetSource(Source("invalid"), "name", "x"); err == nil {
		t.Fatal("accepted invalid source")
	}
	if err := c.Register("name.child", "x"); err == nil {
		t.Fatal("accepted overlapping path")
	}
}

func TestSaveCommentsPermissionsAndFailure(t *testing.T) {
	c := New()
	_ = c.Register("value", uint64(0))
	_ = c.Register("text", "")
	path := filepath.Join(t.TempDir(), "c.toml")
	original := "# heading\nvalue=7 # inline\ntext=\"hash # inside\"\n"
	writeTestFile(t, path, []byte(original), 0600)
	if err := c.LoadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(path); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	if strings.Count(string(data), "# heading") != 1 || strings.Count(string(data), "# inline") != 1 || !strings.Contains(string(data), `hash # inside`) || info.Mode().Perm() != 0600 {
		t.Fatalf("save: %s mode=%v", data, info.Mode())
	}
	before := string(data)
	if err := c.Set("value", uint64(math.MaxUint64)); err != nil {
		t.Fatal(err)
	}
	if err := c.Save(path); !errors.Is(err, ErrFileFormat) {
		t.Fatalf("expected range error, got %v", err)
	}
	after, _ := os.ReadFile(path)
	if string(after) != before {
		t.Fatal("failed save changed destination")
	}
	hidden := New()
	_ = hidden.Register("value", int64(0))
	text := "# a\u2028value = 1\nvalue = 7\n"
	writeTestFile(t, path, []byte(text), 0600)
	mustNoError(t, hidden.LoadFile(path))
	if err := hidden.Save(path); !errors.Is(err, ErrFileFormat) {
		t.Fatalf("saved a comment that can hide text: %v", err)
	}
	if after, _ := os.ReadFile(path); string(after) != text {
		t.Fatal("refused save changed destination")
	}
}

// A save edits the text its destination holds now: a value is set where the
// text reads otherwise, a missing key joins its table, and a key no registration
// takes, an edit made since the load and every comment stay, but in a list's
// table the program removed. A destination that does not parse is refused.
func TestSaveEditsWhatTheDestinationHolds(t *testing.T) {
	src := "# service\n\n[server]\n# the port\nport    = 8080 # inline\nratio = 1 # whole\n# renamed since\nextra = \"kept\"\n" +
		"tls = { cert = \"c\", old = 1 }\n\n# retired\n[old]\nx = 1\n\n# end\n"
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte(src), 0600)
	c := New()
	for key, value := range map[string]any{"server.port": 0, "server.ratio": 0.5, "server.host": "localhost", "server.tls.cert": "", "log.level": "info"} {
		mustNoError(t, c.Register(key, value))
	}
	mustNoError(t, c.LoadFile(path))
	mustNoError(t, c.LoadCLI([]string{"--server.port=9090"}))
	writeTestFile(t, path, []byte(strings.Replace(src, "# end\n", "# tuned by hand\nx2 = 2\n", 1)), 0600)
	mustNoError(t, c.Save(path))
	want := "# service\n\n[server]\n# the port\nport    = 9090 # inline\nratio = 1 # whole\n# renamed since\nextra = \"kept\"\n" +
		"tls = { cert = \"c\", old = 1 }\nhost = \"localhost\"\n\n# retired\n[old]\nx = 1\n\n# tuned by hand\nx2 = 2\n\n[log]\nlevel = \"info\"\n"
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Fatalf("saved\n%s\nwant\n%s", got, want)
	}
	mustNoError(t, c.SaveSource(path, SourceCLI))
	if got, _ := os.ReadFile(path); string(got) != want {
		t.Errorf("a source's save over what holds its values\n%s", got)
	}
	writeTestFile(t, path, []byte("[server"), 0600)
	if err := c.Save(path); !errors.Is(err, ErrDecode) || !strings.HasPrefix(fmt.Sprint(err), `config file "`+path+`": failed to parse TOML: `) {
		t.Errorf("a destination that does not parse: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "[server" {
		t.Errorf("a refused save left %q", got)
	}
	// A list's table keeps the keys no path takes of the held one it pairs with: one
	// that reads the same, the one at its place first, else between two such in order
	// the one toml pairs it with, sharing half its values where the counts differ, a
	// nil field being no key. A held table none pairs with goes with its own.
	type peer struct {
		K string `toml:"k"`
	}
	type host struct {
		Name  string  `toml:"name"`
		Port  int     `toml:"port"`
		Peers []peer  `toml:"peers"`
		Zone  *string `toml:"zone"`
		Rank  *int    `toml:"rank"`
	}
	listed := New()
	mustNoError(t, listed.Register("hosts", []host{}))
	a, b := "# a\n[[hosts]]\nname = \"a\"\nport = 1\nu = \"A\"\n\n", "# b\n[[hosts]]\nname = \"b\"\nport = 2\nu = \"B\"\n"
	twin := "# twin\n[[hosts]]\nname = \"a\"\nport = 1\nu = \"T\"\n"
	for _, tc := range []struct {
		name, held string
		set        []host
		want       string
	}{
		{"written anew", "[[hosts]]\nname = \"a\"\nnmae = 1 # a typo\n", []host{{Name: "a", Port: 22}}, "[[hosts]]\nname = \"a\"\nnmae = 1 # a typo\npeers = []\nport = 22\n"},
		{"one gone, one new", a + b, []host{{Name: "b", Port: 2}, {Name: "c", Port: 2}}, b + "peers = []\n\n[[hosts]]\nname = \"c\"\npeers = []\nport = 2\n"},
		{"one edited, one new", a + b, []host{{Name: "a", Port: 9}, {Name: "b", Port: 2}, {Name: "c", Port: 3}},
			"# a\n[[hosts]]\nname = \"a\"\nport = 9\nu = \"A\"\npeers = []\n\n" + b + "peers = []\n\n[[hosts]]\nname = \"c\"\npeers = []\nport = 3\n"},
		{"one gone, one edited", a + b, []host{{Name: "b", Port: 9}}, strings.Replace(b, "2", "9", 1) + "peers = []\n"},
		{"one edited between two new", b, []host{{Name: "d", Port: 2}, {Name: "b", Port: 7}, {Name: "f", Port: 2}},
			"[[hosts]]\nname = \"d\"\npeers = []\nport = 2\n\n" + strings.Replace(b, "2", "7", 1) + "peers = []\n\n[[hosts]]\nname = \"f\"\npeers = []\nport = 2\n"},
		{"two gone, one new", a + b, []host{{Name: "c", Port: 5}}, "# a\n[[hosts]]\nname = \"c\"\nport = 5\npeers = []\n"},
		{"two alike, the first renamed", a + twin, []host{{Name: "c", Port: 1}, {Name: "a", Port: 1}},
			"# a\n[[hosts]]\nname = \"c\"\nport = 1\nu = \"A\"\npeers = []\n\n" + twin + "peers = []\n"},
		{"nested", "[[hosts]]\nname = \"p\"\nu = \"P\"\n\n[[hosts.peers]]\nk = \"x\"\nv = \"X\"\n\n[[hosts]]\nname = \"q\"\nu = \"Q\"\n",
			[]host{{Name: "p", Peers: []peer{{"x"}, {"y"}}}, {Name: "q"}, {Name: "r"}},
			"[[hosts]]\nname = \"p\"\nu = \"P\"\nport = 0\n\n[[hosts.peers]]\nk = \"x\"\nv = \"X\"\n\n[[hosts.peers]]\nk = \"y\"\n\n" +
				"[[hosts]]\nname = \"q\"\nu = \"Q\"\npeers = []\nport = 0\n\n[[hosts]]\nname = \"r\"\npeers = []\nport = 0\n"},
	} {
		writeTestFile(t, path, []byte(tc.held), 0600)
		mustNoError(t, listed.LoadFile(path))
		mustNoError(t, listed.Set("hosts", tc.set))
		mustNoError(t, listed.Save(path))
		if got, _ := os.ReadFile(path); string(got) != tc.want {
			t.Errorf("%s: the list holds %q", tc.name, got)
		}
	}
	// A new file starts as the template, a source's save as its values alone
	settings := documentConfig(t)
	mustNoError(t, settings.Set("play.sfx", false))
	fresh, source := filepath.Join(t.TempDir(), "new.toml"), filepath.Join(t.TempDir(), "source.toml")
	mustNoError(t, settings.Save(fresh))
	mustNoError(t, settings.SaveSource(source, SourceRuntime))
	if got, _ := os.ReadFile(fresh); string(got) != strings.Replace(docTemplate, "sfx = true", "sfx = false", 1) {
		t.Errorf("a new file holds\n%s", got)
	}
	if got, _ := os.ReadFile(source); string(got) != "[play]\nsfx = false\n" {
		t.Errorf("a source's new file holds %q", got)
	}
}

// A save never writes what its own load refuses: a zero network value, more
// bytes than the load's limit, a name that says another format, or a path
// climbing out of the working directory
func TestSaveWritesWhatLoadReads(t *testing.T) {
	type C struct {
		Net  net.IPNet `toml:"net"`
		IP   net.IP    `toml:"ip"`
		URL  url.URL   `toml:"url"`
		When time.Time `toml:"when"`
		Name string    `toml:"name"`
	}
	dir := filepath.Join(t.TempDir(), "in")
	mustNoError(t, os.Mkdir(dir, 0755))
	t.Chdir(dir)
	c := New()
	mustNoError(t, c.RegisterStruct("", C{}))
	mustNoError(t, c.Save("c.toml"))
	next := New()
	mustNoError(t, next.RegisterStruct("", C{}))
	mustNoError(t, next.LoadFile("c.toml"))
	c.SetSecurityOptions(SecurityOptions{MaxFileSize: 128, PreventPathTraversal: true})
	for path, kind := range map[string]error{"c.json": ErrFileFormat, "sub/c.YAML": ErrFileFormat, "../c.toml": ErrFileAccess} {
		if err := c.Save(path); !errors.Is(err, kind) || c.LoadFile(path) == nil {
			t.Errorf("Save(%q): %v, want %v", path, err, kind)
		}
	}
	mustNoError(t, c.Set("name", strings.Repeat("x", 128)))
	if err := c.Save("c.toml"); !errors.Is(err, ErrFileAccess) {
		t.Errorf("saved past the limit: %v", err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(dir)); len(entries) != 1 {
		t.Errorf("a refused save wrote beside its directory: %v", entries)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a refused save wrote: %v", entries)
	}
}

func FuzzConfigNumericConversions(f *testing.F) {
	for _, v := range []uint64{0, 255, 256, 1 << 63, math.MaxUint64} {
		f.Add(v)
	}
	f.Fuzz(func(t *testing.T, n uint64) {
		var u uint64
		if err := decodeConfig(n, &u); err != nil || u != n {
			t.Fatalf("uint64 loss %d %v", u, err)
		}
		var b uint8
		err := decodeConfig(n, &b)
		if (err == nil) != (n <= 255) || err == nil && uint64(b) != n {
			t.Fatalf("narrowing %d %v", b, err)
		}
		var i int64
		err = decodeConfig(n, &i)
		if (err == nil) != (n <= math.MaxInt64) || err == nil && uint64(i) != n {
			t.Fatalf("signed %d %v", i, err)
		}
	})
}

func TestRegistrationAndRequiredContracts(t *testing.T) {
	type settings struct {
		Port    uint16 `toml:"port" required:"true"`
		private string
	}
	target := settings{Port: 80}
	if _, err := NewBuilder().WithTarget(&target).WithArgs(nil).Build(); !errors.Is(err, ErrValidation) {
		t.Fatalf("required field ignored: %v", err)
	}
	c, err := NewBuilder().WithTarget(&target).WithArgs([]string{"--port=80"}).Build()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AsStruct(); err != nil {
		t.Fatal(err)
	}
	// Once built, a change that leaves a required path to its default is refused
	if err := c.SetPrecedence(SourceDefault, SourceCLI); !errors.Is(err, ErrValidation) || slices.Index(c.GetPrecedence(), SourceCLI) != 1 {
		t.Fatalf("inactive override satisfied required field: %v, precedence %v", err, c.GetPrecedence())
	}
	if err := c.ResetSource(SourceCLI); !errors.Is(err, ErrValidation) || c.Validate() != nil {
		t.Fatalf("a required path lost its value: %v", err)
	}
	// A Config never built holds required paths no source sets yet: Validate alone reports them
	plain := New()
	if err := plain.RegisterStruct("", settings{}); err != nil || plain.Reset() != nil || plain.Validate() == nil {
		t.Fatalf("a required path bound a Config never built: %v", err)
	}
	type wrong struct {
		Port uint64 `toml:"port"`
	}
	if _, err := NewBuilder().WithTarget(&target).WithDefaults(wrong{}).Build(); err == nil {
		t.Fatal("mismatched target schema accepted")
	}
	type duplicate struct {
		A int `toml:"same"`
		B int `toml:"same"`
	}
	empty := New()
	if err := empty.RegisterStruct("", duplicate{}); err == nil || len(empty.GetRegisteredPaths()) != 0 {
		t.Fatal("partial or duplicate schema accepted")
	}
	for _, n := range []float64{math.NaN(), math.Inf(1)} {
		if Positive(n) == nil || NonNegative(n) == nil || Range[float64](0, 10)(n) == nil {
			t.Fatal("non-finite validator input accepted")
		}
	}
}

// A file's value, and a template's, keeps its TOML type: text is no number, true
// or false or list, a number or true or false is no text, and a float no whole
// number, though a whole number is a number. Environment and command-line text,
// and a program's Set, still convert.
func TestAFileValueKeepsItsTOMLType(t *testing.T) {
	type C struct {
		Port  int64         `toml:"port"`
		Ratio float64       `toml:"ratio"`
		On    bool          `toml:"on"`
		Name  string        `toml:"name"`
		Tags  []string      `toml:"tags"`
		Wait  time.Duration `toml:"wait"`
	}
	c, err := NewBuilder().WithTarget(&C{}).WithArgs(nil).Build()
	mustNoError(t, err)
	m := &memStore{}
	for doc, want := range map[string]string{
		`port = "8080"`: "port, line 1: takes a whole number",
		`port = 80.0`:   "port, line 1: takes a whole number",
		`on = "true"`:   "on, line 1: takes true or false",
		`name = 3`:      "name, line 1: takes text",
		`name = true`:   "name, line 1: takes text",
		`tags = "a,b"`:  "tags, line 1: takes a list",
		`tags = [1]`:    "tags[0], line 1: takes text",
	} {
		mustNoError(t, m.Store([]byte(doc+"\n")))
		if err := c.LoadStore(m); !errors.Is(err, ErrTypeMismatch) || err.Error() != want {
			t.Errorf("%s: %v, want %q", doc, err, want)
		}
	}
	mustNoError(t, m.Store([]byte("port = 80\nratio = 1\non = true\nname = \"x\"\ntags = [\"a\"]\nwait = \"1s\"\n")))
	mustNoError(t, c.LoadStore(m))
	mustNoError(t, c.LoadCLI([]string{"--port=8081"}))
	mustNoError(t, c.Set("ratio", "0.5"))
	if v, _ := c.AsStruct(); v.(*C).Port != 8081 || v.(*C).Ratio != 0.5 || v.(*C).Wait != time.Second {
		t.Errorf("read %+v", v)
	}
	if err := c.SetTemplate([]byte("name = 3\n")); !errors.Is(err, ErrTypeMismatch) || err.Error() != "template: name, line 1: takes text" {
		t.Errorf("a template's number as text: %v", err)
	}
}

// A string from a map or a Set is one list entry, as a pattern or a DN may hold
// commas, and so is one in a file's array; environment and command-line text
// splits at commas, a byte list's too
func TestOnlyTextSourcesSplitLists(t *testing.T) {
	type C struct {
		Patterns []string `toml:"patterns"`
		Hosts    []string `toml:"hosts"`
		Tags     []string `toml:"tags"`
		Key      []byte   `toml:"key"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte(`patterns = ["password=\\S{8,64}"]`+"\n"), 0600)
	t.Setenv("ZZ_HOSTS", "a,b")
	t.Setenv("ZZ_KEY", "1,2,255")
	cfg, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("ZZ_").WithArgs([]string{"--tags=x,y"}).WithFile(path).Build()
	if err != nil {
		t.Fatal(err)
	}
	v, err := cfg.AsStruct()
	got := v.(*C)
	if err != nil || !reflect.DeepEqual(got.Patterns, []string{`password=\S{8,64}`}) ||
		!reflect.DeepEqual(got.Hosts, []string{"a", "b"}) || !reflect.DeepEqual(got.Tags, []string{"x", "y"}) ||
		!reflect.DeepEqual(got.Key, []byte{1, 2, 255}) {
		t.Fatalf("%+v %v", got, err)
	}
	var m C
	if err := ScanMap(map[string]any{"patterns": "m,n"}, &m); err != nil || !reflect.DeepEqual(m.Patterns, []string{"m,n"}) {
		t.Fatalf("ScanMap: %+v %v", m, err)
	}
	mustNoError(t, cfg.Set("tags", "p,q"))
	if v, _ := cfg.AsStruct(); !reflect.DeepEqual(v.(*C).Tags, []string{"p,q"}) {
		t.Fatalf("Set: %+v", v)
	}
}

// A failed conversion names the field, never its value: a secret misplaced
// into a numeric field would reach logs and watch events, as text or as a
// number its field cannot hold
func TestConversionErrorsOmitValues(t *testing.T) {
	type C struct {
		Port    int64         `toml:"port"`
		Ratio   float64       `toml:"ratio"`
		On      bool          `toml:"on"`
		Timeout time.Duration `toml:"timeout"`
		Small   uint8         `toml:"small"`
	}
	for _, name := range []string{"ZZ_PORT", "ZZ_RATIO", "ZZ_ON", "ZZ_TIMEOUT"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, "hunter2-secret")
			_, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("ZZ_").Build()
			if err == nil || strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("err = %v", err)
			}
		})
	}
	// A relative name, so the text holds no temporary directory's digits
	t.Chdir(t.TempDir())
	writeTestFile(t, "c.toml", []byte("small = 31337\n"), 0600)
	c := New()
	mustNoError(t, c.RegisterStruct("", C{}))
	if err := c.LoadFile("c.toml"); err == nil || strings.Contains(err.Error(), "31337") {
		t.Fatalf("a number from a file: %v", err)
	}
}

// A value of another kind, or out of its path's range, is refused by what the
// path takes, in no Go type's words: a number where true or false belongs, text
// or a fraction where a whole number does, a value where a table or a list does
func TestARefusalSaysWhatThePathTakes(t *testing.T) {
	type C struct {
		On    bool              `toml:"on"`
		Count int64             `toml:"count"`
		Port  uint16            `toml:"port"`
		Tiny  int8              `toml:"tiny"`
		Size  uint64            `toml:"size"`
		Ratio float64           `toml:"ratio"`
		Name  string            `toml:"name"`
		Tags  []string          `toml:"tags"`
		Meta  map[string]string `toml:"meta"`
		Sub   struct {
			K int64 `toml:"k"`
		} `toml:"sub"`
		At time.Time `toml:"at"`
	}
	c := New()
	mustNoError(t, c.RegisterStruct("", C{}))
	for doc, want := range map[string]string{
		"on = 3":          "on, line 1: takes true or false",
		`count = "x"`:     "count, line 1: takes a whole number",
		"count = 1.5":     "count, line 1: takes a whole number",
		"port = 70000":    "port, line 1: takes a whole number from 0 to 65535",
		"tiny = [1]":      "tiny, line 1: takes a whole number from -128 to 127",
		"size = -1":       "size, line 1: takes a whole number, 0 or more",
		"ratio = true":    "ratio, line 1: takes a number",
		"name = [1]":      "name, line 1: takes text",
		"tags = 3":        "tags, line 1: takes a list",
		"meta = 3":        "meta, line 1: takes a table",
		"sub = 3":         "sub, line 1: takes a table",
		"[sub]\nk = true": "sub.k, line 2: takes a whole number",
		"at = 5":          "at, line 1: invalid time: want RFC 3339",
	} {
		if err := c.LoadStore(holding(doc)); !errors.Is(err, ErrTypeMismatch) || err.Error() != want {
			t.Errorf("%q: %v, want %s", doc, err, want)
		}
	}
}

// An error quotes the text it echoes and escapes the names it gives as a file's,
// a quote kept as written, so a control rune from a source or a program's name
// reaches a log or a terminal escaped
func TestErrorsQuoteWhatTheyEcho(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("[labels]\n\"\\u001b[2J\" = \"x\"\n"), 0600)
	c := New()
	mustNoError(t, c.Register("labels", map[string]int{}))
	t.Setenv("ZZ\x1b[2J", "x")
	named := LoadOptions{EnvTransform: func(string) string { return "ZZ\x1b[2J" }}
	env, both := NewWithOptions(named), NewWithOptions(named)
	mustNoError(t, env.Register("port", int64(0)))
	mustNoError(t, both.Register("a", 0))
	mustNoError(t, both.Register("b", 0))
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	fs.String("\x1b[2J", "", "")
	fs.String("\x1b[3J", "", "")
	mustNoError(t, fs.Parse([]string{"-\x1b[2J=a", "-\x1b[3J=b"}))
	build := func(b *Builder) error { _, err := b.Build(); return err }
	for _, err := range []error{
		build(NewBuilder().WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "-c\x1b[2J"})),
		build(NewBuilder().WithFlags(flagSet{fs}, nil).WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "-c\x1b[2J"})),
		build(NewBuilder().WithArgs([]string{"--c\x1b[2J"}).WithFileDiscovery(FileDiscoveryOptions{CLIFlag: "--c\x1b[2J"})),
		c.LoadFile(path),
		c.LoadFile(filepath.Join(path, "\x1b[2J")),
		env.LoadEnv(""),
		both.LoadEnv(""),
		c.BindFlags(flagSet{flag.NewFlagSet("", flag.ContinueOnError)}, map[string]string{"\x1b[2J": "labels"}),
		c.BindFlags(flagSet{fs}, map[string]string{"\x1b[2J": "nothing"}),
		c.BindFlags(flagSet{fs}, map[string]string{"\x1b[2J": "labels", "\x1b[3J": "labels"}),
		env.BindFlags(flagSet{fs}, map[string]string{"\x1b[2J": "port"}),
		c.Set("\x1b[2J", 1),
		IPAddress("\x1b[2J"),
		OneOf("a", "b")("\x1b[2J"),
	} {
		if err == nil || strings.ContainsRune(err.Error(), 0x1b) {
			t.Fatalf("err = %q", err)
		}
	}
	if err := c.LoadCLI([]string{"--p\"q\x1b[2J"}); err == nil || !strings.HasPrefix(err.Error(), `--p"q\x1b[2J: `) {
		t.Fatalf("a --key: %q", err)
	}
}

// The command line is read by the registered paths: only a path that is no
// boolean takes the next word, so a switch or a key no path takes swallows none;
// a bare --key sets a bool or a *bool; the last repeat wins; and what is no
// --key, with all after "--", comes back in order as Args
func TestCommandLineReadsByTheSchema(t *testing.T) {
	type C struct {
		Dir   string `toml:"dir"`
		Port  int64  `toml:"port"`
		Quiet bool   `toml:"quiet"`
		Debug *bool  `toml:"debug"`
		Any   any    `toml:"any"`
	}
	on := true
	for _, tc := range []struct {
		args    []string
		want    C
		words   []string
		unknown []string
	}{
		{[]string{"--dir=a", "--port", "9000", "--quiet", "--debug", "--any", "x"}, C{"a", 9000, true, &on, "x"}, nil, nil},
		{[]string{"--quiet", "input.log", "--debug", "-q", ""}, C{Quiet: true, Debug: &on}, []string{"input.log", "-q", ""}, nil},
		{[]string{"--port", "-5", "--quiet=false"}, C{Port: -5}, nil, nil},
		{[]string{"--typo", "pos", "--other=1", "--typo"}, C{}, []string{"pos"}, []string{"other", "typo"}},
		{[]string{"in", "--dir", "a", "--", "--port=1", "out"}, C{Dir: "a"}, []string{"in", "--port=1", "out"}, nil},
		{[]string{"--dir", "--dir", "a", "--dir=b", "--port=1", "--port", "2"}, C{Dir: "b", Port: 2}, nil, nil},
	} {
		cfg, err := NewBuilder().WithTarget(&C{}).WithArgs(tc.args).Build()
		mustNoError(t, err)
		got, _ := cfg.AsStruct()
		if !reflect.DeepEqual(got, &tc.want) || !reflect.DeepEqual(cfg.Args(), tc.words) || !reflect.DeepEqual(cfg.UnknownKeys(SourceCLI), tc.unknown) {
			t.Errorf("%q: read %+v, words %q, unknown %q", tc.args, got, cfg.Args(), cfg.UnknownKeys(SourceCLI))
		}
		// A load of no arguments replaces all three, and nil reads no os.Args
		mustNoError(t, cfg.LoadCLI(nil))
		if again, _ := cfg.AsStruct(); !reflect.DeepEqual(again, &C{}) || cfg.Args() != nil || cfg.UnknownKeys(SourceCLI) != nil {
			t.Errorf("%q, then no arguments: %+v, words %q, unknown %q", tc.args, again, cfg.Args(), cfg.UnknownKeys(SourceCLI))
		}
	}
	for _, args := range [][]string{{"--dir", "--quiet"}, {"--port"}, {"--any"}, {"--dir=a", "--dir"}} {
		_, err := NewBuilder().WithTarget(&C{}).WithArgs(args).Build()
		if !errors.Is(err, ErrCLIParse) || !errors.Is(err, ErrTypeMismatch) || !strings.HasSuffix(fmt.Sprint(err), " needs a value") {
			t.Errorf("%q: a bare key on a path that is no boolean: %v", args, err)
		}
	}
}

// A command-line key is a path as Register takes one: each key is its own,
// one under another neither replacing nor dropping it, and its depth is bounded
func TestCommandLineKeysArePaths(t *testing.T) {
	for _, args := range [][]string{{"--a.b=1", "--a=x"}, {"--a=x", "--a.b=1"}} {
		c := New()
		mustNoError(t, c.Register("a.b", ""))
		mustNoError(t, c.LoadCLI(args))
		if v, _ := c.Get("a.b"); v != "1" || !reflect.DeepEqual(c.UnknownKeys(SourceCLI), []string{"a"}) {
			t.Fatalf("%q: a.b = %v, unknown %v", args, v, c.UnknownKeys(SourceCLI))
		}
	}
	for _, arg := range []string{"--" + strings.Repeat("a.", maxValueDepth) + "a=1", "--=x"} {
		if err := New().LoadCLI([]string{arg}); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("%.24q: %v", arg, err)
		}
	}
}

// UnknownKeys lists, by source, what its last load held that no registered path
// takes: the command line's --keys, sorted and without its words, and the
// variables set under the prefix that no path reads, an empty one being unset
func TestUnknownKeysListWhatNoPathTakes(t *testing.T) {
	type C struct {
		Port  int64  `toml:"port"`
		Token string `toml:"token" env:"ZZ_API_TOKEN"`
	}
	for name, value := range map[string]string{"ZZ_PORT": "1", "ZZ_API_TOKEN": "t", "ZZ_PROT": "2", "ZZ_HOTS": "3", "ZZ_EMPTY": "", "YY_PROT": "4"} {
		t.Setenv(name, value)
	}
	c := New()
	mustNoError(t, c.RegisterStruct("", C{}))
	mustNoError(t, c.LoadEnv("ZZ_"))
	mustNoError(t, c.LoadCLI([]string{"--zeta=1", "word", "--alpha", "--port=2", "--zeta"}))
	for source, want := range map[Source][]string{
		SourceCLI: {"alpha", "zeta"}, SourceEnv: {"ZZ_HOTS", "ZZ_PROT"}, SourceFile: nil, SourceRuntime: nil, SourceDefault: nil,
	} {
		if got := c.UnknownKeys(source); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: unknown %q, want %q", source, got, want)
		}
	}
	// What is listed is the caller's copy. A refused load keeps the list of the
	// one before it; a source that is reset, or read without a prefix, has none.
	c.UnknownKeys(SourceCLI)[0], c.Args()[0] = "mine", "mine"
	if err := c.LoadCLI([]string{"--port=x", "--beta"}); err == nil || !reflect.DeepEqual(c.UnknownKeys(SourceCLI), []string{"alpha", "zeta"}) || c.Args()[0] != "word" {
		t.Errorf("after a refused load: %v, unknown %q, words %q", err, c.UnknownKeys(SourceCLI), c.Args())
	}
	none := func(after string) {
		t.Helper()
		if cli, env, words := c.UnknownKeys(SourceCLI), c.UnknownKeys(SourceEnv), c.Args(); cli != nil || env != nil || words != nil {
			t.Errorf("after %s: unknown %q and %q, words %q", after, cli, env, words)
		}
	}
	mustNoError(t, c.ResetSource(SourceCLI))
	mustNoError(t, c.LoadEnv(""))
	none("ResetSource and a load without a prefix")
	mustNoError(t, c.LoadEnv("ZZ_"))
	mustNoError(t, c.LoadCLI([]string{"--gamma", "word"}))
	mustNoError(t, c.Reset())
	none("Reset")
}

// With StrictKeys a command-line key no registration takes fails its load with
// an UnknownKeysError and publishes nothing; a word is no key, and an unknown
// variable is listed but never refused
func TestStrictKeysRefuseAnUnknownCommandLineKey(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	t.Setenv("ZZ_PROT", "1")
	refused := func(err error, text string, keys ...string) {
		t.Helper()
		unknown, ok := errors.AsType[*UnknownKeysError](err)
		if !ok || unknown.Source != SourceCLI || !reflect.DeepEqual(unknown.Keys, keys) ||
			!errors.Is(err, ErrValidation) || !errors.Is(err, ErrCLIParse) || fmt.Sprint(err) != text {
			t.Errorf("err = %v, want %q under ErrValidation and ErrCLIParse", err, text)
		}
	}
	built, err := NewBuilder().WithTarget(&C{}).WithStrictKeys().WithArgs([]string{"--zz", "--port=1", "--prot=9"}).Build()
	if refused(err, "--prot, --zz: unknown keys", "prot", "zz"); built != nil {
		t.Error("a Build with unknown keys gave a Config")
	}
	c, err := NewBuilder().WithTarget(&C{}).WithStrictKeys().WithEnvPrefix("ZZ_").WithArgs([]string{"word", "--port=1"}).Build()
	mustNoError(t, err)
	refused(c.LoadCLI([]string{"--port=2", "--prot=9"}), "--prot: unknown key", "prot")
	if port, _ := c.Get("port"); port != "1" || !reflect.DeepEqual(c.UnknownKeys(SourceEnv), []string{"ZZ_PROT"}) || !reflect.DeepEqual(c.Args(), []string{"word"}) {
		t.Errorf("port = %v, unknown variables %q, words %q", port, c.UnknownKeys(SourceEnv), c.Args())
	}
	refused(NewWithOptions(LoadOptions{StrictKeys: true}).LoadCLI([]string{"--prot=9"}), "--prot: unknown key", "prot")
}

// The file's unknown keys are what the applied document holds that no
// registration takes, named as a document writes them: a key under a registered
// map is taken, a struct's and a list of tables' element type decides inside
// them, and a list's element is named by its index. A document's keys are read
// from the bytes applied: a refused load keeps the list before it.
func TestFileKeysNoPathTakesAreNamed(t *testing.T) {
	type Sink struct {
		Type   string         `toml:"type"`
		Config map[string]any `toml:"config"`
		Skip   string         `toml:"-"`
		hidden string
	}
	type Pipe struct {
		Name  string  `toml:"name"`
		Sinks []*Sink `toml:"plugin_sinks"`
		When  time.Time
	}
	type C struct {
		Pipelines []Pipe          `toml:"pipelines"`
		Limits    map[string]Pipe `toml:"limits"`
		Tags      map[string]any  `toml:"tags"`
		Log       struct {
			Level string `toml:"level"`
		} `toml:"logging"`
	}
	text := `bogus = 1
"logging.level" = "x"
tags = { any = { thing = 1 } }
free = { any = 1 }

[logging]
level = "info"
levle = "debug"

[other]
k = 1

[[pipelines]]
name = "a"
When = "2026-01-01T00:00:00Z"
hidden = "x"

[[pipelines.plugin_sinks]]
type = "console"
confg = { a = 1 }
config = { whatever = { deep = 1 } }

[[pipelines]]
plugin_sinks = [ { type = "t", Skip = "x", "-" = 1 } ]

[limits."q.r"]
nmae = "x"
`
	want := []string{`bogus`, `limits."q.r".nmae`, `logging.levle`, `"logging.level"`, `other`,
		`pipelines[0].hidden`, `pipelines[0].plugin_sinks[0].confg`, `pipelines[1].plugin_sinks[0].-`, `pipelines[1].plugin_sinks[0].Skip`}
	m := &memStore{}
	mustNoError(t, m.Store([]byte(text)))
	c := New()
	mustNoError(t, c.RegisterStruct("", C{}))
	mustNoError(t, c.Register("free", nil))
	mustNoError(t, c.LoadStore(m))
	c.UnknownKeys(SourceFile)[0] = "mine"
	mustNoError(t, m.Store([]byte("zeta = 1\nlogging = 5\n")))
	if err := c.LoadStore(m); err == nil || !slices.Equal(c.UnknownKeys(SourceFile), want) {
		t.Errorf("unknown keys %q, want %q; the refused load: %v", c.UnknownKeys(SourceFile), want, err)
	}
	mustNoError(t, c.ResetSource(SourceFile))
	if keys := c.UnknownKeys(SourceFile); keys != nil {
		t.Errorf("after the file source was reset: %q", keys)
	}
}

// With StrictKeys a file key no registration takes fails its load, at Build,
// by LoadFile and at a watcher's reload, with an UnknownKeysError behind the
// file's name, and nothing is published
func TestStrictKeysRefuseAnUnknownFileKey(t *testing.T) {
	type C struct {
		Port  int64 `toml:"port"`
		Hosts []struct {
			Name string `toml:"name"`
		} `toml:"hosts"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	const text = "prot = 2\nport = 2\n[[hosts]]\nname = \"a\"\nnmae = \"b\"\n"
	refused := func(what string, err error) {
		t.Helper()
		unknown, ok := errors.AsType[*UnknownKeysError](err)
		if want := `config file "` + path + `": unknown keys "hosts[0].nmae" (line 5), "prot" (line 1)`; !ok || unknown.Source != SourceFile || !slices.Equal(unknown.Lines, []int{5, 1}) ||
			!slices.Equal(unknown.Keys, []string{"hosts[0].nmae", "prot"}) || !errors.Is(err, ErrValidation) || fmt.Sprint(err) != want {
			t.Errorf("%s: %v, want %s under ErrValidation", what, err, want)
		}
	}
	writeTestFile(t, path, []byte(text), 0600)
	built, err := NewBuilder().WithTarget(&C{}).WithStrictKeys().WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).Build()
	if refused("Build", err); built != nil {
		t.Error("a Build of a file with unknown keys gave a Config")
	}
	writeTestFile(t, path, []byte("port = 1\n"), 0600)
	c, err := NewBuilder().WithTarget(&C{}).WithStrictKeys().WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).Build()
	mustNoError(t, err)
	w := manualWatcher(t, c, path)
	ch := w.subscribe(1)
	writeTestFile(t, path, []byte(text), 0600)
	events := polled(c, w, ch)
	refused("LoadFile", c.LoadFile(path))
	if port, _ := c.Get("port"); port != int64(1) || c.UnknownKeys(SourceFile) != nil || len(events) != 1 ||
		events[0] != EventReloadError+`:config file "`+path+`": unknown keys "hosts[0].nmae" (line 5), "prot" (line 1)` {
		t.Errorf("port = %v, unknown keys %q, the watcher sent %q", port, c.UnknownKeys(SourceFile), events)
	}
}

// An empty variable is unset, and two paths cannot share one variable name
func TestEnvEmptyIsUnsetAndNamesAreUnique(t *testing.T) {
	type C struct {
		Port int64    `toml:"port"`
		Tags []string `toml:"tags"`
	}
	t.Setenv("ZZ_PORT", "")
	t.Setenv("ZZ_TAGS", "")
	cfg, err := NewBuilder().WithTarget(&C{Port: 80, Tags: []string{"a"}}).WithEnvPrefix("ZZ_").Build()
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := cfg.AsStruct(); v.(*C).Port != 80 || !reflect.DeepEqual(v.(*C).Tags, []string{"a"}) {
		t.Fatalf("empty variables changed values: %+v", v)
	}
	c := New()
	c.Register("a.b_c", "")
	c.Register("a_b.c", "")
	t.Setenv("ZZ_A_B_C", "x")
	if err := c.LoadEnv("ZZ_"); !errors.Is(err, ErrEnvParse) || !errors.Is(err, ErrInvalidPath) || !strings.HasPrefix(err.Error(), "ZZ_A_B_C would set both") {
		t.Fatalf("colliding names: %v", err)
	}
}

// A path's own variable replaces the transform's name in every environment
// load, and in what DiscoverEnv and ExportEnv name
func TestEnvNamesSurviveEveryLoad(t *testing.T) {
	type C struct {
		Pass string `toml:"pass" env:"ZZ_DB_PASSWORD"`
	}
	t.Setenv("ZZ_DB_PASSWORD", "s3cret")
	t.Setenv("ZZ_PASS", "the transform's")
	cfg, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("ZZ_").WithArgs(nil).Build()
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := cfg.Get("pass"); v != "s3cret" {
		t.Fatalf("Build: pass = %v", v)
	}
	if err := cfg.RegisterWithEnv("token", "", "ZZ_API_TOKEN"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZZ_API_TOKEN", "t0ken")
	t.Setenv("ZZ_DB_PASSWORD", "")
	if err := cfg.LoadEnv("ZZ_"); err != nil {
		t.Fatal(err)
	}
	if v, _ := cfg.Get("token"); v != "t0ken" {
		t.Fatalf("LoadEnv: token = %v", v)
	}
	if _, set := cfg.GetSource("pass", SourceEnv); set {
		t.Fatal("an empty variable set pass")
	}
	if got := cfg.DiscoverEnv("ZZ_"); !reflect.DeepEqual(got, map[string]string{"token": "ZZ_API_TOKEN"}) {
		t.Fatalf("DiscoverEnv = %v", got)
	}
	if got := cfg.ExportEnv("ZZ_"); !reflect.DeepEqual(got, map[string]string{"ZZ_API_TOKEN": "t0ken"}) {
		t.Fatalf("ExportEnv = %v", got)
	}
}

// A failed file load matches the one kind that says what failed, from LoadFile
// and from Build alike, and is one line that starts with the file as it was named
func TestFileErrorsCarryOneKind(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	dir := t.TempDir()
	file := func(name, text string) string {
		path := filepath.Join(dir, name)
		writeTestFile(t, path, []byte(text), 0600)
		return path
	}
	kinds := []error{ErrConfigNotFound, ErrFileAccess, ErrFileFormat, ErrDecode, ErrTypeMismatch, ErrValidation}
	for _, tc := range []struct {
		path string
		kind error
		text string
	}{
		{filepath.Join(dir, "missing.toml"), ErrConfigNotFound, " not found"},
		{filepath.Join(dir, `a\b "c".toml`), ErrConfigNotFound, " not found"},
		{dir, ErrFileAccess, ": must be a regular file"},
		{file("named.json", "port = 1"), ErrFileFormat, ": unsupported file format"},
		{file("syntax.toml", "port = "), ErrDecode, ": failed to parse TOML: "},
		{file("type.toml", `port = "x"`), ErrTypeMismatch, ": port, line 1: takes a whole number"},
	} {
		c := New()
		mustNoError(t, c.RegisterStruct("", C{}))
		_, built := NewBuilder().WithTarget(&C{}).WithFile(tc.path).WithArgs(nil).Build()
		for _, err := range []error{c.LoadFile(tc.path), built} {
			for _, kind := range kinds {
				if errors.Is(err, kind) != (kind == tc.kind) {
					t.Errorf("%v: errors.Is(_, %v) = %v", err, kind, kind != tc.kind)
				}
			}
			want := `config file "` + tc.path + `"` + tc.text
			if text := fmt.Sprint(err); !strings.HasPrefix(text, want) || strings.Contains(text, "\n") {
				t.Errorf("text %q, want %s", text, want)
			}
		}
	}
}

// An error of an environment or command-line load matches that origin beside its
// kind and starts with the variable, the --key or the flag as the user wrote it
func TestTextSourceErrorsNameWhatTheUserWrote(t *testing.T) {
	type C struct {
		Port int64 `toml:"port"`
	}
	t.Setenv("ZZ_PORT", "x")
	c := New()
	mustNoError(t, c.RegisterStruct("", C{}))
	for _, tc := range []struct {
		err          error
		origin, kind error
		text         string
	}{
		{c.LoadEnv("ZZ_"), ErrEnvParse, ErrTypeMismatch, "ZZ_PORT: takes a whole number"},
		{c.LoadCLI([]string{"--port=x"}), ErrCLIParse, ErrTypeMismatch, "--port: takes a whole number"},
		{c.LoadCLI([]string{"--po!rt=1"}), ErrCLIParse, ErrInvalidPath, `--po!rt: invalid path segment "po!rt"`},
		{c.BindFlags(parsedFlags(t, "-port=x"), nil), ErrCLIParse, ErrTypeMismatch, "flag -port: takes a whole number"},
		{c.BindFlags(parsedFlags(t, "-other=x"), map[string]string{"other": "port"}), ErrCLIParse, ErrTypeMismatch, "flag -other: takes a whole number"},
	} {
		if !errors.Is(tc.err, tc.origin) || !errors.Is(tc.err, tc.kind) || fmt.Sprint(tc.err) != tc.text {
			t.Errorf("err = %v, want %q under %v and %v", tc.err, tc.text, tc.origin, tc.kind)
		}
	}
}

// parsedFlags is a flag set of the string flags port, name, other and alias and
// the switch check, after it parsed args
func parsedFlags(t *testing.T, args ...string) Flags {
	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	for _, name := range []string{"port", "name", "other", "alias"} {
		fs.String(name, "", "")
	}
	fs.Bool("check", false, "")
	mustNoError(t, fs.Parse(args))
	return flagSet{fs}
}

// The flags a flag set parsed become the command-line source: a flag sets the
// path names maps it to, else the path of its own name, and one that names no
// path is the program's own. A name names maps must be a flag of the set and its
// path registered, and two flags given for one path must agree.
func TestBindFlagsMapsFlagNamesToPaths(t *testing.T) {
	names := map[string]string{"other": "server.host", "alias": "server.host"}
	c := New()
	for path, value := range map[string]any{"server.host": "", "port": int64(80), "name": ""} {
		mustNoError(t, c.Register(path, value))
	}
	bound := func() string {
		host, _ := c.GetSource("server.host", SourceCLI)
		port, _ := c.GetSource("port", SourceCLI)
		_, named := c.GetSource("name", SourceCLI)
		return fmt.Sprintf("%v %v %v %v %v", host, port, named, c.Args(), c.UnknownKeys(SourceCLI))
	}
	mustNoError(t, c.LoadCLI([]string{"--name=x", "--typo"}))
	args := []string{"-other=h", "-alias", "h", "-port=9", "-check", "rest", "-port=1"}
	mustNoError(t, c.BindFlags(parsedFlags(t, args...), names))
	args[5] = "the program's own slice"
	if got := bound(); got != "h 9 false [rest -port=1] []" {
		t.Fatalf("bound %s", got)
	}
	for _, tc := range []struct {
		err  error
		kind error
		text string
	}{
		{c.BindFlags(parsedFlags(t, "-other=a", "-alias=b"), names), ErrTypeMismatch, "flag -other: flag -alias gives server.host another value"},
		{c.BindFlags(parsedFlags(t), map[string]string{"check": "nope"}), ErrPathNotRegistered, `flag -check: path "nope" is not registered`},
		{c.BindFlags(parsedFlags(t, "-other=a"), map[string]string{"othre": "port"}), ErrNotConfigured, "flag -othre: no such flag"},
		{c.BindFlags(nil, nil), ErrNotConfigured, "nil flag set"},
		{c.BindFlags(listedFlags{{"other", "a"}, {"alias", "b"}}, names), ErrTypeMismatch, "flag -other: flag -alias gives server.host another value"},
	} {
		if !errors.Is(tc.err, ErrCLIParse) || !errors.Is(tc.err, tc.kind) || fmt.Sprint(tc.err) != tc.text || bound() != "h 9 false [rest -port=1] []" {
			t.Errorf("err = %v, want %q; bound %s", tc.err, tc.text, bound())
		}
	}
}

// listedFlags is a set of the program's own, its flags given in the order
// written: they are bound by name, as a flag set gives them
type listedFlags [][2]string

func (l listedFlags) Defined(name string) bool {
	return slices.ContainsFunc(l, func(f [2]string) bool { return f[0] == name })
}
func (l listedFlags) Args() []string { return nil }
func (l listedFlags) Each(set func(name, value string)) {
	for _, f := range l {
		set(f[0], f[1])
	}
}

// A change the validators refuse returns the validator's own words and error
// under ErrValidation, a load adding its origin and no place, and leaves every
// value, the version and the snapshot as they were, whichever call made it. A
// clone judges its changes as the Config does.
func TestRefusedChangeKeepsThePriorState(t *testing.T) {
	type C struct {
		Port int64  `toml:"port"`
		Name string `toml:"name"`
	}
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "good.toml"), filepath.Join(dir, "bad.toml")
	writeTestFile(t, good, []byte("port = 8080\n"), 0600)
	writeTestFile(t, bad, []byte("port = 80\n"), 0600)
	// The default passes only under the file; the second refusal is a path without a reason
	var low, bare error = errors.New("port is below 1024"), &KeyError{Path: "name"}
	c, err := NewBuilder().WithTarget(&C{Port: 80}).WithFile(good).WithEnvPrefix("QQ_").WithArgs([]string{"--stale", "kept"}).
		WithTypedValidator(func(c *C) error {
			if c.Port < 1024 {
				return low
			}
			return nil
		}).
		WithValidator(func(c *Config) error {
			if name, _ := c.Get("name"); name == "bare" {
				return bare
			}
			return nil
		}).Build()
	mustNoError(t, err)
	t.Setenv("ZZ_PORT", "80")
	t.Setenv("YY_NAME", "bare")
	held := func() string {
		snapshot, err := c.AsStruct()
		return fmt.Sprint(c.Debug(), c.version.Load(), c.UnknownKeys(SourceCLI), c.UnknownKeys(SourceEnv), c.Args(), snapshot, err)
	}
	before := held()
	for name, tc := range map[string]struct {
		change func() error
		origin error
		want   error
	}{
		"Set":             {func() error { return c.Set("port", 80) }, nil, low},
		"SetSource":       {func() error { return c.SetSource(SourceEnv, "port", "80") }, nil, low},
		"SetAll":          {func() error { return c.SetAll(SourceFile, map[string]any{"name": "x", "port": int64(80)}) }, nil, low},
		"LoadFile":        {func() error { return c.LoadFile(bad) }, nil, low},
		"LoadEnv":         {func() error { return c.LoadEnv("ZZ_") }, ErrEnvParse, low},
		"LoadCLI":         {func() error { return c.LoadCLI([]string{"--port=80", "word", "--typo"}) }, ErrCLIParse, low},
		"BindFlags":       {func() error { return c.BindFlags(parsedFlags(t, "-port=80", "word"), nil) }, ErrCLIParse, low},
		"Reset":           {c.Reset, nil, low},
		"ResetSource":     {func() error { return c.ResetSource(SourceFile) }, nil, low},
		"SetPrecedence":   {func() error { return c.SetPrecedence(SourceDefault, SourceFile) }, nil, low},
		"SetLoadOptions":  {func() error { return c.SetLoadOptions(LoadOptions{Sources: []Source{SourceDefault}}) }, nil, low},
		"Unregister":      {func() error { return c.Unregister("port") }, nil, low},
		"Register":        {func() error { return c.Register("name", "bare") }, nil, bare},
		"RegisterStruct":  {func() error { return c.RegisterStruct("", C{Port: 80, Name: "bare"}) }, nil, bare},
		"Clone":           {func() error { return c.Clone().Set("port", 80) }, nil, low},
		"LoadEnv, key":    {func() error { return c.LoadEnv("YY_") }, ErrEnvParse, bare},
		"LoadCLI, key":    {func() error { return c.LoadCLI([]string{"--name=bare"}) }, ErrCLIParse, bare},
		"BindFlags, key":  {func() error { return c.BindFlags(parsedFlags(t, "-name=bare"), nil) }, ErrCLIParse, bare},
		"SetSource, key":  {func() error { return c.SetSource(SourceDefault, "name", "bare") }, nil, bare},
		"SetSource, file": {func() error { return c.SetSource(SourceFile, "port", int64(80)) }, nil, low},
	} {
		err := tc.change()
		if !errors.Is(err, ErrValidation) || !errors.Is(err, tc.want) || fmt.Sprint(err) != tc.want.Error() {
			t.Errorf("%s: err = %v, want %q under ErrValidation", name, err, tc.want)
		}
		if errors.Is(err, ErrEnvParse) != (tc.origin == ErrEnvParse) || errors.Is(err, ErrCLIParse) != (tc.origin == ErrCLIParse) {
			t.Errorf("%s: err = %v, want the origin %v alone", name, err, tc.origin)
		}
		if after := held(); after != before {
			t.Errorf("%s: the refused change left\n%s\nwant\n%s", name, after, before)
		}
	}
}

// Readers see a publication whole or not at all: two values a load sets together
// never read apart, in a snapshot or a scan, and a refused load is never seen
func TestReadersSeeAPublicationWhole(t *testing.T) {
	type C struct {
		A int64 `toml:"a"`
		B int64 `toml:"b"`
	}
	c, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("QQ_").WithArgs(nil).
		WithTypedValidator(func(c *C) error {
			if c.A != c.B {
				return errors.New("a and b differ")
			}
			return nil
		}).Build()
	mustNoError(t, err)
	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				var scanned C
				snapshot, err := c.AsStruct()
				if err == nil {
					err = c.Scan(&scanned)
				}
				if err != nil || snapshot.(*C).A != snapshot.(*C).B || scanned.A != scanned.B {
					t.Errorf("read %+v and %+v apart: %v", snapshot, scanned, err)
					return
				}
			}
		})
	}
	for i := range 300 {
		n := fmt.Sprint(i)
		mustNoError(t, c.LoadCLI([]string{"--a=" + n, "--b=" + n}))
		if err := c.LoadCLI([]string{"--a=" + n, "--b=-1"}); !errors.Is(err, ErrValidation) {
			t.Fatalf("a and b apart: %v", err)
		}
	}
	close(stop)
	readers.Wait()
}

// One publication runs at a time, from its assembly to its swap: of changes made
// together none is lost, and no two are judged at once
func TestPublicationsRunOneAtATime(t *testing.T) {
	var judging, together atomic.Int32
	c, err := NewBuilder().WithEnvPrefix("QQ_").WithArgs(nil).WithValidator(func(*Config) error {
		if judging.Add(1) > 1 {
			together.Add(1)
		}
		runtime.Gosched() // lets another change in, were it not held off
		judging.Add(-1)
		return nil
	}).Build()
	mustNoError(t, err)
	const writers, rounds = 8, 100
	for i := range writers {
		mustNoError(t, c.Register(fmt.Sprint("p", i), 0))
	}
	var changes sync.WaitGroup
	for i := range writers {
		changes.Go(func() {
			for n := 1; n <= rounds; n++ {
				if err := c.Set(fmt.Sprint("p", i), n); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	changes.Wait()
	for i := range writers {
		if v, _ := c.Get(fmt.Sprint("p", i)); v != rounds {
			t.Errorf("p%d = %v: its last Set, of %d, was lost", i, v, rounds)
		}
	}
	if n := together.Load(); n != 0 {
		t.Errorf("%d changes were judged beside another", n)
	}
}

// A value its path refuses is a KeyError at the registered path, whichever layer
// refuses it, and reads path: reason
func TestRefusedValueIsAKeyError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("[server]\nport = \"x\"\n"), 0600)
	t.Setenv("ZZ_SERVER_PORT", "x")
	c := New()
	mustNoError(t, c.Register("server.port", int64(80)))
	for layer, err := range map[string]error{
		"Set":       c.Set("server.port", "x"),
		"SetSource": c.SetSource(SourceFile, "server.port", "x"),
		"default":   c.Register("server.port", make(chan int)),
		"file":      c.LoadFile(path),
		"env":       c.LoadEnv("ZZ_"),
		"cli":       c.LoadCLI([]string{"--server.port=x"}),
		"flag":      c.BindFlags(parsedFlags(t, "-port=x"), map[string]string{"port": "server.port"}),
	} {
		if key, ok := errors.AsType[*KeyError](err); !ok || key.Path != "server.port" || !errors.Is(err, ErrTypeMismatch) {
			t.Errorf("%s: %v", layer, err)
		}
	}
	if err := c.Set("server.port", "x"); err.Error() != "server.port: takes a whole number" {
		t.Errorf("Set: %v", err)
	}
}

// What a path's type takes, a snapshot can copy: a value the copier would refuse
// is refused on its way in, at its path, from a file, a Set and a default alike,
// so Build fills no target with a state AsStruct fails on. Text of that kind
// reads as the type's other refusals do.
func TestTypeCheckRefusesWhatASnapshotCannotCopy(t *testing.T) {
	type C struct {
		Addr net.IP    `toml:"addr"`
		Link url.URL   `toml:"link"`
		When time.Time `toml:"when"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	for _, tc := range []struct {
		key, line string
		value     any
		reason    string
	}{
		{"addr", "addr = [1, 2, 3]", []byte{1, 2, 3}, "invalid IP value"}, // no address has three bytes
		{"link", `link = "http://host/%ff"`, "http://host/%ff", "invalid URL"},
		{"when", `when = "2000-01-01T00:00:00+24:00"`, "2000-01-01T00:00:00+24:00", "invalid time: want RFC 3339"},
	} {
		writeTestFile(t, path, []byte(tc.line+"\n"), 0600)
		var target C
		built, err := NewBuilder().WithTarget(&target).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).Build()
		if key, ok := errors.AsType[*KeyError](err); built != nil || !ok || key.Path != tc.key || !reflect.DeepEqual(target, C{}) {
			t.Errorf("Build of %s: %v, target %+v", tc.line, err, target)
		}
		c, err := NewBuilder().WithTarget(&C{}).WithEnvPrefix("QQ_").WithArgs(nil).Build()
		mustNoError(t, err)
		for _, err := range []error{c.Set(tc.key, tc.value), c.SetSource(SourceDefault, tc.key, tc.value)} {
			if key, ok := errors.AsType[*KeyError](err); !ok || key.Path != tc.key || !errors.Is(err, ErrTypeMismatch) || key.Err.Error() != tc.reason {
				t.Errorf("%s: %v, want a KeyError saying %q", tc.key, err, tc.reason)
			}
		}
		if _, err := c.AsStruct(); err != nil {
			t.Errorf("%s: after the refusals, AsStruct: %v", tc.key, err)
		}
		c.Get(tc.key) // copies the default: one the copier refuses would panic here
	}
}

// A value where registered paths need a table is refused at the key the file
// wrote, and of several refusals the first in path order is the one reported,
// the same on every load
func TestRefusalNamesTheSameKeyEveryLoad(t *testing.T) {
	c := New()
	for _, path := range []string{"logging.level", "logging.file.dir", "logging.file.size", "server.port"} {
		mustNoError(t, c.Register(path, ""))
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	for text, want := range map[string]string{
		"server = 6\nlogging = 5\n":                      "logging",
		"[logging]\nfile = 5\n":                          "logging.file",
		"[server]\nport = [1]\n[logging]\nlevel = [1]\n": "logging.level",
	} {
		writeTestFile(t, path, []byte(text), 0600)
		for range 32 {
			err := c.LoadFile(path)
			if key, ok := errors.AsType[*KeyError](err); !ok || key.Path != want || !errors.Is(err, ErrTypeMismatch) {
				t.Fatalf("%q: %v, want a KeyError at %s", text, err, want)
			}
		}
	}
}

// A value a document's load refuses is a KeyError whose Key is what the
// document wrote, an element of the path's value by its keys and indexes as
// UnknownKeys spells them, and whose Line is the line that is written on; Path
// stays the registered path and Err the reason alone. A Set names the element
// and no line; the environment and the command line read as they did.
func TestARefusalNamesItsElementAndItsLine(t *testing.T) {
	type Rule struct {
		Every int      `toml:"every"`
		Tags  []string `toml:"tags"`
	}
	type C struct {
		Port  int `toml:"port"`
		Strip struct {
			Left []Rule `toml:"left"`
		} `toml:"strip"`
		Limits map[string]map[string]int `toml:"limits"`
		Grid   [][]int                   `toml:"grid"`
		Ports  []int                     `toml:"ports"`
		Copy   []string                  `toml:"copy" single:"true"`
		Keys   map[string][]string       `toml:"keys" single:"true"`
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	writeTestFile(t, path, []byte("port = 1\n"), 0600)
	c, err := NewBuilder().WithTarget(&C{}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(nil).Build()
	mustNoError(t, err)
	w := manualWatcher(t, c, path)
	events := w.subscribe(1)
	refusal := func(what string, err error, path, key string, line int, reason string) {
		t.Helper()
		refused, ok := errors.AsType[*KeyError](err)
		if !ok || !errors.Is(err, ErrTypeMismatch) || *refused != (KeyError{Path: path, Key: key, Line: line, Err: refused.Err, in: refused.in}) || refused.Err.Error() != reason {
			t.Errorf("%s: %v (%+v), want %s at %s, line %d: %s", what, err, refused, path, key, line, reason)
		}
	}
	for doc, want := range map[string]struct {
		path, key string
		line      int
		reason    string
	}{
		"# head\n\nport = \"x\"\n": {"port", "port", 3, wholeInt},
		"[[strip.left]]\nevery = 1\n\n[[strip.left]]\ntags = [\"a\"]\nevery = \"often\"\n": {"strip.left", "strip.left[1].every", 6, wholeInt},
		"strip = { left = [{ every = 1 },\n  { tags = [\"a\",\n    2] }] }\n":              {"strip.left", "strip.left[1].tags[1]", 3, "takes text"},
		"[limits.\"q.r\"]\nn = 1\n\"m n\" = true\n":                                        {"limits", `limits."q.r"."m n"`, 3, wholeInt},
		"grid = [[1, 2],\n  [3, \"x\"]]\n":                                                 {"grid", "grid[1][1]", 2, wholeInt},
		"strip = 5\n":                                                                      {"strip", "strip", 1, "takes a table"},
		"\ncopy = 5\n":                                                                     {"copy", "copy", 2, "takes text"}, // one value, where the document wrote no list
		"copy = [\"a\", 5]\n":                                                              {"copy", "copy[1]", 1, "takes text"},
		"[keys]\na = \"x\"\nb = 5\n":                                                       {"keys", "keys.b", 3, "takes text"},
		"[keys]\nb = [\"x\",\n  5]\n":                                                      {"keys", "keys.b[1]", 3, "takes text"},
	} {
		text := fmt.Sprintf("%s, line %d: %s", want.key, want.line, want.reason)
		err := c.LoadStore(holding(doc))
		if refusal(doc, err, want.path, want.key, want.line, want.reason); fmt.Sprint(err) != text {
			t.Errorf("%q: a store's load reads %v, want %s", doc, err, text)
		}
		writeTestFile(t, path, []byte(doc), 0600)
		text = `config file "` + path + `": ` + text
		err = c.LoadFile(path)
		if refusal(doc, err, want.path, want.key, want.line, want.reason); fmt.Sprint(err) != text {
			t.Errorf("%q: a file's load reads %v, want %s", doc, err, text)
		}
		writeTestFile(t, path, []byte(doc+"# again\n"), 0600)
		if got := polled(c, w, events); !slices.Equal(got, []string{EventReloadError + ":" + text}) {
			t.Errorf("%q: the watcher sent %q, want %s", doc, got, text)
		}
	}
	err = c.Set("strip.left", []any{map[string]any{"every": 1}, map[string]any{"every": "often"}})
	if refusal("Set", err, "strip.left", "strip.left[1].every", 0, wholeInt); fmt.Sprint(err) != "strip.left[1].every: "+wholeInt {
		t.Errorf("Set: %v", err)
	}
	if err := c.Set("copy", time.Time{}); fmt.Sprint(err) != "copy: takes text" {
		t.Errorf("Set of one value at a single path: %v", err)
	}
	t.Setenv("ZZ_PORTS", "1,x")
	for name, err := range map[string]error{"ZZ_PORTS": c.LoadEnv("ZZ_"), "--ports": c.LoadCLI([]string{"--ports=1,x"})} {
		if refusal(name, err, "ports", "ports", 0, "index 1: "+wholeInt); fmt.Sprint(err) != name+": index 1: "+wholeInt {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A value no file can hold is named by its element too, with no line: no document wrote it
	type count struct {
		N uint64 `toml:"n"`
	}
	mustNoError(t, c.Register("big", []count{}))
	mustNoError(t, c.Set("big", []count{{1}, {1 << 63}}))
	err = c.SaveSource(path, SourceRuntime)
	if refused, ok := errors.AsType[*KeyError](err); !ok || !errors.Is(err, ErrFileFormat) || refused.Path != "big" || refused.Key != "big[1].n" || refused.Line != 0 ||
		fmt.Sprint(err) != `config file "`+path+`": big[1].n: exceeds the TOML integer range` {
		t.Errorf("a save of a value no file can hold: %v", err)
	}
	for text, built := range map[string]*KeyError{
		"a: no":         {Path: "a", Err: errors.New("no")},
		"a":             {Path: "a"},
		"a[1], line 2":  {Path: "a", Key: "a[1]", Line: 2},
		"a.b: no":       {Path: "a", Key: "a.b", Err: errors.New("no")},
		"a, line 9: no": {Path: "a", Line: 9, Err: errors.New("no")},
	} {
		if built.Error() != text {
			t.Errorf("%+v reads %q, want %q", built, built, text)
		}
	}
	for text, unknown := range map[string]*UnknownKeysError{
		`unknown key "a"`:                              {Source: SourceFile, Keys: []string{"a"}},
		`unknown key "a", line 7`:                      {Source: SourceFile, Keys: []string{"a"}, Lines: []int{7}},
		`unknown keys "a", "b" (line 7), "c"`:          {Source: SourceFile, Keys: []string{"a", "b", "c"}, Lines: []int{0, 7, 0}},
		`unknown keys "a" (line 2), "b.c[0]" (line 1)`: {Source: SourceFile, Keys: []string{"a", "b.c[0]"}, Lines: []int{2, 1}},
		"--a, --b: unknown keys":                       {Source: SourceCLI, Keys: []string{"a", "b"}},
	} {
		if unknown.Error() != text {
			t.Errorf("%+v reads %q, want %q", unknown, unknown, text)
		}
	}
}

// A KeyError the validators return, alone or joined, comes back from a load of
// a document in a copy that tells its Key, the Path, and the line the document
// writes it on where the file supplies the path: it still matches theirs,
// which is left as it was. One they wrap in words of their own stays theirs.
func TestAValidatorsKeyErrorGetsTheLineOfItsPath(t *testing.T) {
	type C struct {
		Port  int    `toml:"port"`
		Floor int    `toml:"floor"`
		Name  string `toml:"name"`
		Play  struct {
			Slowest int `toml:"slowest"`
			Fastest int `toml:"fastest"`
		} `toml:"play"`
	}
	low, slow, fast := &KeyError{Path: "port", Err: errors.New("is below the floor")}, &KeyError{Path: "play.slowest", Err: errBeats}, &KeyError{Path: "play.fastest", Err: errBeats}
	ghost := &KeyError{Path: "ghost", Err: errors.New("is no path")}
	rules := func(c *C) error {
		var refused []error
		if c.Port < c.Floor {
			refused = append(refused, low)
		}
		if c.Play.Slowest > c.Play.Fastest {
			refused = append(refused, slow, fast)
		}
		switch c.Name {
		case "wrapped":
			return fmt.Errorf("the name: %w", &KeyError{Path: "name", Err: errors.New("is taken")})
		case "ghost":
			return ghost
		}
		return errors.Join(refused...)
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	build := func(doc string, args ...string) (*Config, error) {
		writeTestFile(t, path, []byte(doc), 0600)
		return NewBuilder().WithTarget(&C{Port: 8080, Floor: 1024, Play: struct {
			Slowest int `toml:"slowest"`
			Fastest int `toml:"fastest"`
		}{7, 27}}).WithFile(path).WithEnvPrefix("QQ_").WithArgs(args).WithTypedValidator(rules).Build()
	}
	c, err := build("")
	mustNoError(t, err)
	w := manualWatcher(t, c, path)
	events := w.subscribe(1)
	_, built := build("# c\nport = 80\n")
	_, masked := build("# c\nport = 80\n", "--port=90")
	for name, tc := range map[string]struct {
		err   error
		text  string
		named []*KeyError // each, as the validators hold it
		lines []int
	}{
		"a load":                         {c.LoadStore(holding("# c\nport = 80\n")), "port, line 2: is below the floor", []*KeyError{low}, []int{2}},
		"Build":                          {built, "port, line 2: is below the floor", []*KeyError{low}, []int{2}},
		"a path another source supplies": {masked, "port: is below the floor", []*KeyError{low}, []int{0}},
		"several joined, one the document does not write": {c.LoadStore(holding("port = 9\n\n[play]\nslowest = 50\n")),
			"port, line 1: is below the floor\nplay.slowest, line 4: " + errBeats.Error() + "\nplay.fastest: " + errBeats.Error(), []*KeyError{low, slow, fast}, []int{1, 4, 0}},
		"wrapped in their words": {c.LoadStore(holding("name = \"wrapped\"\n")), "the name: name: is taken", nil, nil},
	} {
		if !errors.Is(tc.err, ErrValidation) || fmt.Sprint(tc.err) != tc.text {
			t.Errorf("%s: %v, want %q under ErrValidation", name, tc.err, tc.text)
		}
		told := keyErrors(tc.err, nil)
		for i, theirs := range tc.named {
			if !errors.Is(tc.err, theirs) || theirs.Key != "" || theirs.Line != 0 || len(told) != len(tc.named) ||
				told[i] == theirs || told[i].Path != theirs.Path || told[i].Key != theirs.Path || told[i].Line != tc.lines[i] || told[i].Err != theirs.Err {
				t.Errorf("%s: %v tells %+v of the validators' %+v, want line %d", name, tc.err, told, theirs, tc.lines[i])
			}
		}
		if tc.named == nil && (len(told) != 1 || told[0].Key != "" || told[0].Line != 0) {
			t.Errorf("%s: %+v", name, told)
		}
	}
	writeTestFile(t, path, []byte("\n\nport = 70\n"), 0600)
	if got := polled(c, w, events); !slices.Equal(got, []string{EventReloadError + ":port, line 3: is below the floor"}) {
		t.Errorf("the watcher sent %q", got)
	}
	// LoadUpgraded tells the lines of what the store holds, not of the text it applies
	mustNoError(t, c.LoadCLI([]string{"--floor=5000"}))
	if _, err := c.LoadUpgraded(holding("stray = 1\n# kept\nport = 2000\n")); !errors.Is(err, low) || fmt.Sprint(err) != "port, line 3: is below the floor" {
		t.Errorf("LoadUpgraded: %v", err)
	}
	// What an Upgrade cannot reset is returned with its Key, and no line: the document writes none of it
	_, _, err = c.Upgrade([]byte("name = \"ghost\"\n"))
	if told := keyErrors(err, nil); !errors.Is(err, ghost) || len(told) != 1 || *told[0] != (KeyError{Path: "ghost", Key: "ghost", Err: ghost.Err, in: ghost}) || ghost.Key != "" {
		t.Errorf("Upgrade: %v, %+v", err, told)
	}
}

type lineHost struct {
	Name   string            `toml:"name"`
	Ports  []int             `toml:"ports"`
	Labels map[string]string `toml:"labels"`
}

// lineSettings stands for a program's settings in the test of a refusal's
// place: values in tables, lists, lists of lists and a list's tables
type lineSettings struct {
	Name string         `toml:"name"`
	Port int            `toml:"port"`
	Tags []string       `toml:"tags"`
	Grid [][]int        `toml:"grid"`
	Meta map[string]int `toml:"meta"`
	Sub  struct {
		Level int `toml:"level"`
		Deep  struct {
			N int `toml:"n"`
		} `toml:"deep"`
	} `toml:"sub"`
	Hosts []lineHost `toml:"hosts"`
}

// lineDocument writes a document of lineSettings in a layout r draws: tables
// under headers, as dotted keys or inline, lists on one line or several. Its
// value number refuse, by the order written, is one its type refuses, and with
// stray set a key no path takes is written at each place that can hold one.
type lineDocument struct {
	r      *rand.Rand
	text   strings.Builder
	values int    // those written so far
	refuse int    // the one to refuse, -1 for none
	stray  bool   // keys no path takes are written too
	key    string // what was refused, as UnknownKeys spells it
	token  string // and its text
	strays []string
}

// value is the text of the next value, at key, of a number or of text
func (d *lineDocument) value(key string, number bool) string {
	text, bad := fmt.Sprintf(`"v%d"`, d.values), fmt.Sprint(13570+d.values)
	if number {
		text, bad = fmt.Sprint(d.r.IntN(90)), fmt.Sprintf(`"bad%d"`, d.values)
	}
	if d.values++; d.values-1 == d.refuse {
		d.key, d.token, text = key, bad, bad
	}
	return text
}

// unknown is a key no path takes, written in the table at, or none
func (d *lineDocument) unknown(at string) (statements []string) {
	if d.stray && d.r.IntN(3) == 0 {
		name := fmt.Sprint("zz", len(d.strays))
		d.strays = append(d.strays, at+name)
		statements = append(statements, name+" = 1")
	}
	return statements
}

// list is a list of n values at key, on one line or with an element a line
func (d *lineDocument) list(key string, n int, element func(key string) string) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = element(fmt.Sprintf("%s[%d]", key, i))
	}
	if n > 0 && d.r.IntN(2) == 0 {
		return "[\n  " + strings.Join(parts, ",\n  ") + ",\n]"
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// table writes the statements of the table at key: under a header, else among
// the root's own statements, as dotted keys or inline
func (d *lineDocument) table(key string, statements []string, headed bool) {
	switch {
	case headed:
		d.text.WriteString("\n[" + key + "]\n" + strings.Join(statements, "\n") + "\n")
	case d.r.IntN(2) == 0 || strings.Contains(strings.Join(statements, ""), "\n"):
		for _, statement := range statements {
			d.text.WriteString(key + "." + statement + "\n")
		}
	default:
		d.text.WriteString(key + " = { " + strings.Join(statements, ", ") + " }\n")
	}
}

func (d *lineDocument) write() string {
	r := d.r
	keys := []string{"a", "b-1", "k 1", "q.r", `e"s\`}
	number := func(key string) string { return d.value(key, true) }
	entries := func(at string, number bool) (statements []string) {
		r.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
		for _, k := range keys[:r.IntN(4)] {
			statements = append(statements, toml.Key{k}.String()+" = "+d.value(at+"."+toml.Key{k}.String(), number))
		}
		return statements
	}
	if r.IntN(2) == 0 {
		d.text.WriteString("# the name\nname = " + d.value("name", false) + " # here\n")
	}
	if r.IntN(2) == 0 {
		d.text.WriteString("port = " + number("port") + "\n\n")
	}
	if r.IntN(2) == 0 {
		d.text.WriteString("tags = " + d.list("tags", r.IntN(4), func(key string) string { return d.value(key, false) }) + "\n")
	}
	if r.IntN(2) == 0 {
		d.text.WriteString("grid = " + d.list("grid", r.IntN(3), func(key string) string { return d.list(key, 1+r.IntN(2), number) }) + "\n")
	}
	for _, statement := range d.unknown("") {
		d.text.WriteString(statement + "\n")
	}
	var tables []func(headed bool)
	if r.IntN(2) == 0 {
		tables = append(tables, func(headed bool) { d.table("meta", entries("meta", true), headed) })
	}
	if r.IntN(2) == 0 {
		tables = append(tables, func(headed bool) {
			sub := append(d.unknown("sub."), "level = "+number("sub.level"))
			switch r.IntN(3) {
			case 0:
				sub = append(sub, "deep = { n = "+number("sub.deep.n")+" }")
			case 1:
				sub = append(sub, "deep.n = "+number("sub.deep.n"))
			}
			d.table("sub", sub, headed)
		})
	}
	hosts, inline := r.IntN(3), r.IntN(3) == 0
	host := func(i int) (statements []string) {
		at := fmt.Sprintf("hosts[%d]", i)
		statements = d.unknown(at + ".")
		if r.IntN(3) > 0 {
			statements = append(statements, "name = "+d.value(at+".name", false))
		}
		if r.IntN(2) == 0 {
			if inline {
				statements = append(statements, "ports = ["+number(at+".ports[0]")+", "+number(at+".ports[1]")+"]")
			} else {
				statements = append(statements, "ports = "+d.list(at+".ports", r.IntN(3), number))
			}
		}
		if r.IntN(2) == 0 {
			statements = append(statements, "labels = { "+strings.Join(entries(at+".labels", false), ", ")+" }")
		}
		return statements
	}
	if inline && hosts > 0 {
		var each []string
		for i := range hosts {
			each = append(each, "{ "+strings.Join(host(i), ", ")+" }")
		}
		d.text.WriteString("hosts = [" + strings.Join(each, ",\n  ") + "]\n")
	}
	for i := 0; i < len(tables); i++ { // some before the first header, as dotted keys or inline
		if r.IntN(2) == 0 {
			tables[i](false)
			tables = slices.Delete(tables, i, i+1)
			i--
		}
	}
	// The list's tables come in order, the others between them
	for i := 0; i < hosts && !inline || len(tables) > 0; {
		if i < hosts && !inline && (len(tables) == 0 || r.IntN(2) == 0) {
			d.text.WriteString("\n[[hosts]]\n" + strings.Join(host(i), "\n") + "\n")
			i++
			continue
		}
		tables[0](true)
		tables = tables[1:]
	}
	return d.text.String()
}

// Over generated documents: the one value a load refuses is named by a Key
// that reads back, as UnknownKeys spells keys, to that value in the document,
// on the line that holds it; and each key StrictKeys refuses to the key no path
// takes, on its line
func TestARefusalsKeyAndLineLeadToWhatTheDocumentWrote(t *testing.T) {
	build := func(strict bool) *Config {
		b := NewBuilder().WithTarget(&lineSettings{}).WithArgs(nil)
		if strict {
			b.WithStrictKeys()
		}
		c, err := b.Build()
		mustNoError(t, err)
		return c
	}
	c, strict := build(false), build(true)
	// held is what tree holds at key, and the last of key's keys as the document spells it
	held := func(tree map[string]any, key string) (value any, last string) {
		steps, ok := keySteps(key)
		if !ok {
			t.Fatalf("%q is no key as UnknownKeys spells one", key)
		}
		value = tree
		for _, step := range steps {
			switch at := value.(type) {
			case map[string]any:
				value, last = at[step.(string)], toml.Key{step.(string)}.String()
			case []any:
				value = at[step.(int)]
			case []map[string]any:
				value = at[step.(int)]
			default:
				t.Fatalf("%q leads through %v, which holds nothing", key, value)
			}
		}
		return value, last
	}
	refusals, strays := 0, 0
	for seed := range uint64(1500) {
		count := lineDocument{r: rand.New(rand.NewPCG(seed, 13)), refuse: -1}
		count.write()
		d := lineDocument{r: rand.New(rand.NewPCG(seed, 13)), refuse: -1, stray: seed%3 == 0}
		if !d.stray && count.values > 0 {
			d.refuse = int(seed/3) % count.values
		}
		doc := d.write()
		tree, err := toml.NewParser([]byte(doc)).Parse()
		if err != nil {
			t.Fatalf("seed %d: the generator wrote what does not parse: %v\n%s", seed, err, doc)
		}
		lines := strings.Split(doc, "\n")
		if d.stray {
			err := strict.LoadStore(holding(doc))
			unknown, _ := errors.AsType[*UnknownKeysError](err)
			if len(d.strays) == 0 {
				if err != nil {
					t.Fatalf("seed %d: %v\n%s", seed, err, doc)
				}
				continue
			}
			slices.Sort(d.strays)
			if unknown == nil || !slices.Equal(slices.Sorted(slices.Values(unknown.Keys)), d.strays) || len(unknown.Lines) != len(unknown.Keys) {
				t.Fatalf("seed %d: %v, want the keys %q\n%s", seed, err, d.strays, doc)
			}
			for i, key := range unknown.Keys {
				value, last := held(tree, key)
				if line := unknown.Lines[i]; value != int64(1) || line < 1 || !strings.Contains(lines[line-1], last+" = 1") {
					t.Fatalf("seed %d: %q, line %d, which reads %v\n%s", seed, key, line, value, doc)
				}
				strays++
			}
			continue
		}
		err = c.LoadStore(holding(doc))
		if d.refuse < 0 {
			if err != nil {
				t.Fatalf("seed %d: %v\n%s", seed, err, doc)
			}
			continue
		}
		refused, ok := errors.AsType[*KeyError](err)
		if !ok || refused.Key != d.key || !strings.HasPrefix(refused.Key, refused.Path) || refused.Line < 1 || refused.Line > len(lines) {
			t.Fatalf("seed %d: %v (%+v), want %s refused\n%s", seed, err, refused, d.key, doc)
		}
		value, last := held(tree, refused.Key)
		line, written := lines[refused.Line-1], fmt.Sprint(value)
		if text, ok := value.(string); ok {
			written = strconv.Quote(text)
		}
		if written != d.token {
			t.Fatalf("seed %d: %s leads to %#v, not to %s\n%s", seed, refused.Key, value, d.token, doc)
		}
		if !strings.Contains(line, d.token) || !strings.HasSuffix(refused.Key, "]") && !strings.Contains(line, last) {
			t.Fatalf("seed %d: %s is on line %d, %q, which does not hold %s\n%s", seed, refused.Key, refused.Line, line, d.token, doc)
		}
		refusals++
	}
	if refusals < 700 || strays < 300 {
		t.Errorf("%d refusals and %d keys no path takes were checked: the generator writes too few", refusals, strays)
	}
}

// Two types that hold each other, two pointers each way: no type holds itself
// directly, and a walk without the refusal doubles at every level
type (
	selfHolderA struct{ L, R *selfHolderB }
	selfHolderB struct{ L, R *selfHolderA }
)

// RegisterStruct refuses a schema decode could not serve and registers none of
// it: a toml tag holding a dot, a type that contains itself, even through
// another, and a field whose struct type has no exported field, unless that one
// is tagged toml:"-"
func TestRegisterStructRefusesWhatDecodeCannotServe(t *testing.T) {
	for name, tc := range map[string]struct {
		schema any
		reason string
	}{
		"DottedTag": {struct {
			X int `toml:"a.b"`
		}{}, "holds a dot"},
		"SelfContainingType": {selfHolderA{}, "contains itself"},
		"NoExportedField": {struct {
			Bind netip.Addr `toml:"bind"`
		}{}, "no exported field"},
	} {
		t.Run(name, func(t *testing.T) {
			c := New()
			done := make(chan error, 1)
			go func() { done <- c.RegisterStruct("", tc.schema) }()
			select {
			case err := <-done:
				if !errors.Is(err, ErrTypeMismatch) || !strings.Contains(err.Error(), tc.reason) || len(c.GetRegisteredPaths()) != 0 {
					t.Fatalf("err = %v, registered %v", err, c.GetRegisteredPaths())
				}
			case <-time.After(5 * time.Second):
				t.Fatal("RegisterStruct did not return")
			}
		})
	}
	mustNoError(t, New().RegisterStruct("", struct {
		Bind netip.Addr `toml:"-"`
	}{}))
}

// A field tagged toml:"-" is no setting to the copier either: a target may hold
// a func or a lock there, which a snapshot leaves zero
func TestCopierSkipsFieldsThatAreNoSetting(t *testing.T) {
	type C struct {
		Port int        `toml:"port"`
		Hook func()     `toml:"-"`
		Mu   sync.Mutex `toml:"-"`
	}
	cfg, err := NewBuilder().WithTarget(&C{Port: 80, Hook: func() {}}).WithArgs(nil).Build()
	mustNoError(t, err)
	if v, err := cfg.AsStruct(); err != nil || v.(*C).Port != 80 || v.(*C).Hook != nil {
		t.Fatalf("snapshot %+v, %v", v, err)
	}
}
