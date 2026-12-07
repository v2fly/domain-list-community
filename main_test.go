package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	router "github.com/v2fly/v2ray-core/v5/app/router/routercommon"
	"google.golang.org/protobuf/proto"
)

// The code under test is configured by the command line flags and reports to
// os.Stdout. Tests replace both of them, so they must not run in parallel.

// setFlag sets a command line flag until the end of the test.
func setFlag(t *testing.T, target *string, value string) {
	t.Helper()
	orig := *target
	*target = value
	t.Cleanup(func() { *target = orig })
}

// captureStdout returns what fn has written to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatalf("failed to create the file capturing stdout: %v", err)
	}
	defer file.Close()
	orig := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = orig }()
	fn()
	output, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatalf("failed to read the file capturing stdout: %v", err)
	}
	return string(output)
}

// assertErr fails the test if err does not match want: no error is wanted for
// an empty want, otherwise an error whose message contains want.
func assertErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Fatalf("got unexpected error: %v", err)
	case want != "" && err == nil:
		t.Fatalf("got no error, want error containing %q", want)
	case want != "" && !strings.Contains(err.Error(), want):
		t.Fatalf("got error %q, want error containing %q", err, want)
	}
}

// assertOutput fails the test if output lacks any of the wanted messages.
func assertOutput(t *testing.T, output string, want []string) {
	t.Helper()
	for _, message := range want {
		if !strings.Contains(output, message) {
			t.Errorf("output = %q, want it to contain %q", output, message)
		}
	}
}

// writeTree creates files in the directory root. The files are keyed by their
// slash separated path relative to root, a trailing slash makes a directory.
func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(path, 0755); err != nil {
				t.Fatalf("failed to create directory %q: %v", name, err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatalf("failed to create the directory of %q: %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0644); err != nil {
			t.Fatalf("failed to write file %q: %v", name, err)
		}
	}
}

// listFiles returns the sorted names of the regular files in dir.
func listFiles(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil { // Nothing can be in a directory which does not exist
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		}
	}
	return names
}

// readDat returns the lists of a dat file, each of them formatted as its name
// followed by its rules: "NAME: Type:value@attr Type:value".
func readDat(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("failed to read dat: %v", err)
	}
	geoSiteList := new(router.GeoSiteList)
	if err := proto.Unmarshal(data, geoSiteList); err != nil {
		t.Fatalf("failed to unmarshal dat %q: %v", path, err)
	}
	lists := make([]string, 0, len(geoSiteList.Entry))
	for _, site := range geoSiteList.Entry {
		var b strings.Builder
		b.WriteString(site.CountryCode)
		b.WriteByte(':')
		for _, domain := range site.Domain {
			fmt.Fprintf(&b, " %s:%s", domain.Type, domain.Value)
			for _, attr := range domain.Attribute {
				fmt.Fprintf(&b, "@%s", attr.Key)
			}
		}
		lists = append(lists, b.String())
	}
	return lists
}

// loadLists returns a processor which has loaded the lists, given as the
// content of data files keyed by their names.
func loadLists(t *testing.T, lists map[string]string) *Processor {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir, lists)
	p := &Processor{parsedListByName: make(map[string]*ParsedList)}
	for name := range lists {
		if err := p.loadData(strings.ToUpper(name), filepath.Join(dir, name)); err != nil {
			t.Fatalf("loadData(%q) got unexpected error: %v", name, err)
		}
	}
	return p
}

// loadEntries parses rules, given as the lines of a data file, into entries.
func loadEntries(t *testing.T, rules ...string) []*Entry {
	t.Helper()
	p := loadLists(t, map[string]string{"rules": strings.Join(rules, "\n")})
	return p.parsedListByName["RULES"].Entries
}

func plains(entries []*Entry) []string {
	result := make([]string, 0, len(entries))
	for _, entry := range entries {
		result = append(result, entry.Plain)
	}
	return result
}

func assertList(t *testing.T, p *Processor, name string, want []string) {
	t.Helper()
	pl, exist := p.parsedListByName[name]
	if !exist {
		t.Fatalf("list %q does not exist", name)
	}
	assertPlains(t, name, pl.FinalEntries, want)
}

func assertPlains(t *testing.T, name string, entries []*Entry, want []string) {
	t.Helper()
	if got := plains(entries); !slices.Equal(got, want) {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestMakeProtoList(t *testing.T) {
	boolAttr := func(key string) *router.Domain_Attribute {
		return &router.Domain_Attribute{Key: key, TypedValue: &router.Domain_Attribute_BoolValue{BoolValue: true}}
	}
	testCases := []struct {
		name    string
		entries []*Entry
		want    []*router.Domain
	}{
		{name: "no entries"},
		{
			name: "rule types",
			entries: []*Entry{
				{Type: "domain", Value: "example.com"},
				{Type: "full", Value: "www.example.com"},
				{Type: "keyword", Value: "example"},
				{Type: "regexp", Value: `^example\.com$`},
			},
			want: []*router.Domain{
				{Type: router.Domain_RootDomain, Value: "example.com"},
				{Type: router.Domain_Full, Value: "www.example.com"},
				{Type: router.Domain_Plain, Value: "example"},
				{Type: router.Domain_Regex, Value: `^example\.com$`},
			},
		},
		{
			name:    "attributes",
			entries: []*Entry{{Type: "full", Value: "www.example.com", Attrs: []string{"ads", "cn"}}},
			want: []*router.Domain{{
				Type:      router.Domain_Full,
				Value:     "www.example.com",
				Attribute: []*router.Domain_Attribute{boolAttr("ads"), boolAttr("cn")},
			}},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := makeProtoList("EXAMPLE", tc.entries)
			want := &router.GeoSite{CountryCode: "EXAMPLE", Domain: tc.want}
			if !proto.Equal(got, want) {
				t.Errorf("makeProtoList() = %v, want %v", got, want)
			}
		})
	}
}

func TestLoadTasks(t *testing.T) {
	testCases := []struct {
		name    string
		noFile  bool
		content string
		want    []DatTask
		wantErr string
	}{
		{
			name: "all modes",
			content: `[
				{"name": "all.dat", "mode": "all"},
				{"name": "allow.dat", "mode": "allowlist", "lists": ["cn", "geolocation-!cn"]},
				{"name": "deny.dat", "mode": "denylist", "lists": ["category-ads-all"]}
			]`,
			want: []DatTask{
				{Name: "all.dat", Mode: ModeAll},
				{Name: "allow.dat", Mode: ModeAllowlist, Lists: []string{"cn", "geolocation-!cn"}},
				{Name: "deny.dat", Mode: ModeDenylist, Lists: []string{"category-ads-all"}},
			},
		},
		{name: "no tasks", content: `[]`},
		{name: "missing name", content: `[{"mode": "all"}]`, wantErr: "task[0]: name is required"},
		{name: "missing mode", content: `[{"name": "a.dat"}]`, wantErr: `task[0] "a.dat": invalid mode ""`},
		{
			name:    "unknown mode",
			content: `[{"name": "a.dat", "mode": "all"}, {"name": "b.dat", "mode": "blocklist"}]`,
			wantErr: `task[1] "b.dat": invalid mode "blocklist"`,
		},
		{name: "invalid json", content: `[{"name": "a.dat",`, wantErr: "failed to decode json"},
		{name: "not a list of tasks", content: `{"name": "a.dat", "mode": "all"}`, wantErr: "failed to decode json"},
		{name: "empty file", wantErr: "failed to decode json"},
		{name: "missing file", noFile: true, wantErr: "profile.json"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "profile.json")
			if !tc.noFile {
				if err := os.WriteFile(path, []byte(tc.content), 0644); err != nil {
					t.Fatalf("failed to write the profile: %v", err)
				}
			}
			got, err := loadTasks(path)
			assertErr(t, err, tc.wantErr)
			equal := slices.EqualFunc(got, tc.want, func(a, b DatTask) bool {
				return a.Name == b.Name && a.Mode == b.Mode && slices.Equal(a.Lists, b.Lists)
			})
			if !equal {
				t.Errorf("loadTasks() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestAssembleDat(t *testing.T) {
	newGeoSites := func(names ...string) *GeoSites {
		gs := &GeoSites{SiteIdx: make(map[string]int, len(names))}
		for i, name := range names {
			gs.Sites = append(gs.Sites, &router.GeoSite{
				CountryCode: name,
				Domain:      []*router.Domain{{Type: router.Domain_RootDomain, Value: strings.ToLower(name) + ".example"}},
			})
			gs.SiteIdx[name] = i
		}
		return gs
	}
	allLists := []string{"APPLE", "CN", "GOOGLE"}
	testCases := []struct {
		name       string
		lists      []string // Lists of the source data, defaults to allLists
		task       DatTask
		outputDir  string // Relative to a temporary directory
		wantFile   string
		wantLists  []string
		wantErr    string
		wantOutput []string
	}{
		{
			name:      "all",
			task:      DatTask{Name: "dlc.dat", Mode: ModeAll},
			wantFile:  "dlc.dat",
			wantLists: allLists,
		},
		{
			name:      "file name is normalized",
			task:      DatTask{Name: "Custom/DLC-Tiny.DAT", Mode: ModeAll},
			wantFile:  "dlc-tiny.dat",
			wantLists: allLists,
		},
		{
			name:      "allowlist",
			task:      DatTask{Name: "dlc.dat", Mode: ModeAllowlist, Lists: []string{"google", "Apple", "GOOGLE"}},
			wantFile:  "dlc.dat",
			wantLists: []string{"APPLE", "GOOGLE"},
		},
		{
			name:    "allowlist with unknown list",
			task:    DatTask{Name: "dlc.dat", Mode: ModeAllowlist, Lists: []string{"cn", "missing"}},
			wantErr: `list "missing" not found for allowlist task`,
		},
		{
			name:    "allowlist without lists",
			task:    DatTask{Name: "dlc.dat", Mode: ModeAllowlist},
			wantErr: "allowlist needs at least one valid list",
		},
		{
			name:      "denylist",
			task:      DatTask{Name: "dlc.dat", Mode: ModeDenylist, Lists: []string{"google", "Apple", "GOOGLE"}},
			wantFile:  "dlc.dat",
			wantLists: []string{"CN"},
		},
		{
			name:       "denylist with unknown list",
			task:       DatTask{Name: "dlc.dat", Mode: ModeDenylist, Lists: []string{"cn", "missing"}},
			wantFile:   "dlc.dat",
			wantLists:  []string{"APPLE", "GOOGLE"},
			wantOutput: []string{`[Warn] list "missing" not found in denylist task "dlc.dat"`},
		},
		{
			name:       "denylist without lists",
			task:       DatTask{Name: "dlc.dat", Mode: ModeDenylist},
			wantFile:   "dlc.dat",
			wantLists:  allLists,
			wantOutput: []string{`[Warn] nothing to deny in task "dlc.dat"`},
		},
		{
			name:     "denylist of all lists",
			task:     DatTask{Name: "dlc.dat", Mode: ModeDenylist, Lists: []string{"apple", "cn", "google"}},
			wantFile: "dlc.dat",
		},
		{
			name:    "unknown mode",
			task:    DatTask{Name: "dlc.dat", Mode: "blocklist"},
			wantErr: `invalid mode "blocklist"`,
		},
		{
			name:    "list which cannot be marshaled",
			lists:   []string{"\xff"}, // Invalid UTF-8
			task:    DatTask{Name: "dlc.dat", Mode: ModeAll},
			wantErr: "failed to marshal",
		},
		{
			name:      "missing output directory",
			task:      DatTask{Name: "dlc.dat", Mode: ModeAll},
			outputDir: "missing",
			wantErr:   `failed to write file "dlc.dat"`,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			setFlag(t, outputDir, filepath.Join(dir, tc.outputDir))
			lists := tc.lists
			if lists == nil {
				lists = allLists
			}
			gs := newGeoSites(lists...)

			var err error
			output := captureStdout(t, func() { err = gs.assembleDat(tc.task) })
			assertErr(t, err, tc.wantErr)
			assertOutput(t, output, tc.wantOutput)

			var wantFiles []string
			if tc.wantFile != "" {
				wantFiles = []string{tc.wantFile}
			}
			if gotFiles := listFiles(t, dir); !slices.Equal(gotFiles, wantFiles) {
				t.Fatalf("generated files = %v, want %v", gotFiles, wantFiles)
			}
			if tc.wantFile == "" {
				return
			}
			want := make([]string, 0, len(tc.wantLists))
			for _, name := range tc.wantLists {
				want = append(want, name+": RootDomain:"+strings.ToLower(name)+".example")
			}
			if got := readDat(t, filepath.Join(dir, tc.wantFile)); !slices.Equal(got, want) {
				t.Errorf("lists of %q = %q, want %q", tc.wantFile, got, want)
			}
		})
	}
}

func TestWritePlainList(t *testing.T) {
	testCases := []struct {
		name      string
		listName  string
		existing  string // Content the exported file has before, if not empty
		rules     []string
		outputDir string // Relative to a temporary directory
		wantFile  string
		want      string
		wantErr   string
	}{
		{
			name:     "one rule per line",
			listName: "example",
			rules:    []string{"domain:example.com", "full:www.example.com @ads @cn", "keyword:example", `regexp:^example\.com$`},
			wantFile: "example.txt",
			want:     "domain:example.com\nfull:www.example.com:@ads,@cn\nkeyword:example\nregexp:^example\\.com$\n",
		},
		{
			name:     "file name is in lower case",
			listName: "Geolocation-!CN",
			rules:    []string{"example.com"},
			wantFile: "geolocation-!cn.txt",
			want:     "domain:example.com\n",
		},
		{
			name:     "existing file is replaced",
			listName: "example",
			existing: "domain:example.org\ndomain:example.net\n",
			rules:    []string{"example.com"},
			wantFile: "example.txt",
			want:     "domain:example.com\n",
		},
		{
			name:      "missing output directory",
			listName:  "example",
			rules:     []string{"example.com"},
			outputDir: "missing",
			wantErr:   "example.txt",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			setFlag(t, outputDir, filepath.Join(dir, tc.outputDir))
			if tc.existing != "" {
				writeTree(t, dir, map[string]string{tc.wantFile: tc.existing})
			}

			err := writePlainList(tc.listName, loadEntries(t, tc.rules...))
			assertErr(t, err, tc.wantErr)
			if tc.wantErr != "" {
				return
			}
			if gotFiles := listFiles(t, dir); !slices.Equal(gotFiles, []string{tc.wantFile}) {
				t.Fatalf("exported files = %v, want %v", gotFiles, []string{tc.wantFile})
			}
			got, err := os.ReadFile(filepath.Join(dir, tc.wantFile))
			if err != nil {
				t.Fatalf("failed to read the exported list: %v", err)
			}
			if string(got) != tc.want {
				t.Errorf("exported list = %q, want %q", got, tc.want)
			}
		})
	}
}

// longestDomain is a domain name of the maximum length, which begins with
// labels of the maximum length.
var longestDomain = strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 61)

func TestParseEntry(t *testing.T) {
	testCases := []struct {
		name     string
		typ      string
		rule     string
		want     Entry
		wantAffs []string
		wantErr  string
	}{
		{
			name: "domain", typ: "domain", rule: "Example.COM",
			want: Entry{Type: "domain", Value: "example.com", Plain: "domain:example.com"},
		},
		{
			name: "full", typ: "full", rule: "WWW.Example.com",
			want: Entry{Type: "full", Value: "www.example.com", Plain: "full:www.example.com"},
		},
		{
			name: "sorted attrs", typ: "full", rule: "a.example.com @cn @ads",
			want: Entry{Type: "full", Value: "a.example.com", Attrs: []string{"ads", "cn"}, Plain: "full:a.example.com:@ads,@cn"},
		},
		{
			name: "duplicated attrs", typ: "domain", rule: "example.com @ads @ads",
			want: Entry{Type: "domain", Value: "example.com", Attrs: []string{"ads"}, Plain: "domain:example.com:@ads"},
		},
		{
			name: "attrs in upper case", typ: "domain", rule: "example.com @CN @!CN",
			want: Entry{Type: "domain", Value: "example.com", Attrs: []string{"!cn", "cn"}, Plain: "domain:example.com:@!cn,@cn"},
		},
		{
			name: "affiliations", typ: "domain", rule: "example.com &other @ads",
			want:     Entry{Type: "domain", Value: "example.com", Attrs: []string{"ads"}, Plain: "domain:example.com:@ads"},
			wantAffs: []string{"OTHER"},
		},
		{
			name: "multiple affiliations", typ: "full", rule: "example.com &list-a &LIST-B &geolocation-!cn",
			want:     Entry{Type: "full", Value: "example.com", Plain: "full:example.com"},
			wantAffs: []string{"LIST-A", "LIST-B", "GEOLOCATION-!CN"},
		},
		{
			name: "extra whitespace", typ: "domain", rule: " \texample.com \t @ads  ",
			want: Entry{Type: "domain", Value: "example.com", Attrs: []string{"ads"}, Plain: "domain:example.com:@ads"},
		},
		{
			name: "regexp", typ: "regexp", rule: `^example\.com$`,
			want: Entry{Type: "regexp", Value: `^example\.com$`, Plain: `regexp:^example\.com$`},
		},
		{
			name: "regexp keeps its case", typ: "regexp", rule: `^Example\.COM$ @ADS`,
			want: Entry{Type: "regexp", Value: `^Example\.COM$`, Attrs: []string{"ads"}, Plain: `regexp:^Example\.COM$:@ads`},
		},
		{
			name: "tld", typ: "domain", rule: "google",
			want: Entry{Type: "domain", Value: "google", Plain: "domain:google"},
		},
		{
			name: "hyphen inside", typ: "domain", rule: "my-example.com",
			want: Entry{Type: "domain", Value: "my-example.com", Plain: "domain:my-example.com"},
		},
		{
			name: "longest label", typ: "domain", rule: strings.Repeat("a", 63) + ".com",
			want: Entry{Type: "domain", Value: strings.Repeat("a", 63) + ".com", Plain: "domain:" + strings.Repeat("a", 63) + ".com"},
		},
		{
			name: "longest domain", typ: "full", rule: longestDomain,
			want: Entry{Type: "full", Value: longestDomain, Plain: "full:" + longestDomain},
		},
		{
			name: "keyword allows partial", typ: "keyword", rule: "-ads-",
			want: Entry{Type: "keyword", Value: "-ads-", Plain: "keyword:-ads-"},
		},
		{
			name: "keyword in upper case", typ: "keyword", rule: "GooGle",
			want: Entry{Type: "keyword", Value: "google", Plain: "keyword:google"},
		},
		{name: "invalid regexp", typ: "regexp", rule: "^example(", wantErr: `invalid regexp "^example("`},
		{name: "invalid keyword", typ: "keyword", rule: "exa_mple", wantErr: `invalid keyword: "exa_mple"`},
		{name: "empty rule", typ: "domain", rule: "   ", wantErr: "empty domain rule"},
		{name: "unknown type", typ: "prefix", rule: "example.com", wantErr: `unknown rule type: "prefix"`},
		{name: "invalid domain", typ: "domain", rule: "exa_mple.com @ads", wantErr: `invalid domain: "exa_mple.com"`},
		{name: "non ascii domain", typ: "domain", rule: "exämple.com", wantErr: `invalid domain: "exämple.com"`},
		{name: "missing domain", typ: "domain", rule: "@ads", wantErr: `invalid domain: "@ads"`},
		{name: "empty label", typ: "domain", rule: "example..com", wantErr: `invalid domain: "example..com"`},
		{name: "trailing dot", typ: "full", rule: "example.com.", wantErr: `invalid domain: "example.com."`},
		{name: "leading dot", typ: "domain", rule: ".example.com", wantErr: `invalid domain: ".example.com"`},
		{name: "leading hyphen", typ: "domain", rule: "-example.com", wantErr: `invalid domain: "-example.com"`},
		{name: "trailing hyphen", typ: "full", rule: "example-.com", wantErr: `invalid domain: "example-.com"`},
		{name: "overlong label", typ: "domain", rule: strings.Repeat("a", 64) + ".com", wantErr: "invalid domain"},
		{name: "overlong domain", typ: "full", rule: longestDomain + "d", wantErr: "invalid domain"},
		{name: "empty attr", typ: "domain", rule: "example.com @", wantErr: `invalid attribute: ""`},
		{name: "invalid attr", typ: "domain", rule: "example.com @ads @a_b", wantErr: `invalid attribute: "a_b"`},
		{name: "empty affiliation", typ: "domain", rule: "example.com &", wantErr: `invalid affiliation: ""`},
		{name: "invalid affiliation", typ: "domain", rule: "example.com &other &a_b", wantErr: `invalid affiliation: "A_B"`},
		{name: "unknown field", typ: "domain", rule: "example.com ads", wantErr: `unknown field: "ads"`},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			entry, affs, err := parseEntry(tc.typ, tc.rule)
			assertErr(t, err, tc.wantErr)
			if tc.wantErr != "" {
				return
			}
			if entry.Type != tc.want.Type || entry.Value != tc.want.Value || entry.Plain != tc.want.Plain || !slices.Equal(entry.Attrs, tc.want.Attrs) {
				t.Errorf("parseEntry(%q, %q) = %+v, want %+v", tc.typ, tc.rule, *entry, tc.want)
			}
			if !slices.Equal(affs, tc.wantAffs) {
				t.Errorf("parseEntry(%q, %q) affiliations = %v, want %v", tc.typ, tc.rule, affs, tc.wantAffs)
			}
		})
	}
}

func TestParseInclusion(t *testing.T) {
	testCases := []struct {
		name    string
		rule    string
		want    Inclusion
		wantErr string
	}{
		{name: "plain", rule: "other-list", want: Inclusion{Source: "OTHER-LIST"}},
		{name: "filters", rule: "other @ads @-cn", want: Inclusion{Source: "OTHER", MustAttrs: []string{"ads"}, BanAttrs: []string{"cn"}}},
		{
			name: "multiple filters", rule: "geolocation-!cn \t@ads @-!cn @cn @-test",
			want: Inclusion{Source: "GEOLOCATION-!CN", MustAttrs: []string{"ads", "cn"}, BanAttrs: []string{"!cn", "test"}},
		},
		{name: "upper case", rule: "OTHER @ADS @-CN", want: Inclusion{Source: "OTHER", MustAttrs: []string{"ads"}, BanAttrs: []string{"cn"}}},
		{name: "empty attr", rule: "other @", wantErr: `invalid must attribute: ""`},
		{name: "invalid attr", rule: "other @ads @a_b", wantErr: `invalid must attribute: "a_b"`},
		{name: "empty ban attr", rule: "other @-", wantErr: `invalid ban attribute: ""`},
		{name: "invalid ban attr", rule: "other @-cn @-a_b", wantErr: `invalid ban attribute: "a_b"`},
		{name: "empty rule", rule: " ", wantErr: "empty inclusion"},
		{name: "invalid name", rule: "other@list", wantErr: `invalid included list name: "OTHER@LIST"`},
		{name: "affiliation", rule: "other &another", wantErr: "affiliation is not allowed for inclusion"},
		{name: "unknown field", rule: "other ads", wantErr: `unknown field: "ads"`},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			inc, err := parseInclusion(tc.rule)
			assertErr(t, err, tc.wantErr)
			if tc.wantErr != "" {
				return
			}
			if inc.Source != tc.want.Source || !slices.Equal(inc.MustAttrs, tc.want.MustAttrs) || !slices.Equal(inc.BanAttrs, tc.want.BanAttrs) {
				t.Errorf("parseInclusion(%q) = %+v, want %+v", tc.rule, *inc, tc.want)
			}
		})
	}
}

func TestValidateDomainChars(t *testing.T) {
	testCases := []struct {
		name   string
		domain string
		want   bool
	}{
		{name: "letters digits dots and hyphens", domain: "az-09.example", want: true},
		{name: "part of a domain", domain: "-ads-.", want: true},
		{name: "empty", domain: "", want: false},
		{name: "upper case", domain: "Example.com", want: false},
		{name: "underscore", domain: "exa_mple.com", want: false},
		{name: "space", domain: "example .com", want: false},
		{name: "non ascii", domain: "exämple.com", want: false},
		{name: "before lower case letters", domain: "`", want: false},
		{name: "after lower case letters", domain: "{", want: false},
		{name: "before digits", domain: "/", want: false},
		{name: "after digits", domain: ":", want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateDomainChars(tc.domain); got != tc.want {
				t.Errorf("validateDomainChars(%q) = %v, want %v", tc.domain, got, tc.want)
			}
		})
	}
}

func TestValidateDomainName(t *testing.T) {
	testCases := []struct {
		name   string
		domain string
		want   bool
	}{
		{name: "domain", domain: "example.com", want: true},
		{name: "subdomain", domain: "a.b-c.0.example.com", want: true},
		{name: "tld", domain: "com", want: true},
		{name: "longest label", domain: strings.Repeat("a", 63) + ".com", want: true},
		{name: "longest domain", domain: longestDomain, want: true},
		{name: "empty", domain: "", want: false},
		{name: "invalid character", domain: "exa_mple.com", want: false},
		{name: "upper case", domain: "Example.com", want: false},
		{name: "empty label", domain: "example..com", want: false},
		{name: "leading dot", domain: ".example.com", want: false},
		{name: "trailing dot", domain: "example.com.", want: false},
		{name: "label with leading hyphen", domain: "www.-example.com", want: false},
		{name: "label with trailing hyphen", domain: "www.example-.com", want: false},
		{name: "hyphen only label", domain: "www.-.com", want: false},
		{name: "overlong label", domain: strings.Repeat("a", 64) + ".com", want: false},
		{name: "overlong domain", domain: longestDomain + "d", want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateDomainName(tc.domain); got != tc.want {
				t.Errorf("validateDomainName(%q) = %v, want %v", tc.domain, got, tc.want)
			}
		})
	}
}

func TestValidateAttrChars(t *testing.T) {
	testCases := []struct {
		name string
		attr string
		want bool
	}{
		{name: "letters and digits", attr: "az09", want: true},
		{name: "exclamation mark", attr: "!cn", want: true},
		{name: "empty", attr: "", want: false},
		{name: "upper case", attr: "CN", want: false},
		{name: "hyphen", attr: "a-b", want: false},
		{name: "underscore", attr: "a_b", want: false},
		{name: "at sign", attr: "@ads", want: false},
		{name: "non ascii", attr: "ädv", want: false},
		{name: "before lower case letters", attr: "`", want: false},
		{name: "after lower case letters", attr: "{", want: false},
		{name: "before digits", attr: "/", want: false},
		{name: "after digits", attr: ":", want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateAttrChars(tc.attr); got != tc.want {
				t.Errorf("validateAttrChars(%q) = %v, want %v", tc.attr, got, tc.want)
			}
		})
	}
}

func TestValidateSiteName(t *testing.T) {
	testCases := []struct {
		name     string
		siteName string
		want     bool
	}{
		{name: "letters and digits", siteName: "AZ09", want: true},
		{name: "hyphen and exclamation mark", siteName: "GEOLOCATION-!CN", want: true},
		{name: "empty", siteName: "", want: false},
		{name: "lower case", siteName: "google", want: false},
		{name: "underscore", siteName: "A_B", want: false},
		{name: "dot", siteName: "A.B", want: false},
		{name: "space", siteName: "A B", want: false},
		{name: "non ascii", siteName: "ÄB", want: false},
		{name: "before upper case letters", siteName: "@", want: false},
		{name: "after upper case letters", siteName: "[", want: false},
		{name: "before digits", siteName: "/", want: false},
		{name: "after digits", siteName: ":", want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateSiteName(tc.siteName); got != tc.want {
				t.Errorf("validateSiteName(%q) = %v, want %v", tc.siteName, got, tc.want)
			}
		})
	}
}

func TestLoadData(t *testing.T) {
	testCases := []struct {
		name        string
		noFile      bool
		content     string
		wantEntries map[string][]string // Entries of all the lists by list name
		wantIncs    []Inclusion         // Inclusions of the loaded list
		wantErr     string
		wantErrIs   error
	}{
		{
			name:        "empty file",
			wantEntries: map[string][]string{"TEST-LIST": nil},
		},
		{
			name:        "default type is domain",
			content:     "example.com\n",
			wantEntries: map[string][]string{"TEST-LIST": {"domain:example.com"}},
		},
		{
			name:    "rule types",
			content: "domain:example.com\nfull:www.example.com\nkeyword:example\nregexp:^example\\.com$\n",
			wantEntries: map[string][]string{
				"TEST-LIST": {"domain:example.com", "full:www.example.com", "keyword:example", `regexp:^example\.com$`},
			},
		},
		{
			name:        "types in upper case",
			content:     "FULL:www.example.com\nInclude:other\n",
			wantEntries: map[string][]string{"TEST-LIST": {"full:www.example.com"}},
			wantIncs:    []Inclusion{{Source: "OTHER"}},
		},
		{
			name:        "regexp with colons",
			content:     "regexp:^(?:www|cdn)\\.example\\.com$\n",
			wantEntries: map[string][]string{"TEST-LIST": {`regexp:^(?:www|cdn)\.example\.com$`}},
		},
		{
			name:        "comments and blank lines",
			content:     "# Comment\n\n \t \nexample.com # Trailing comment\n#full:hidden.example.com\n\t full:www.example.com @cn\t#Attached comment\n",
			wantEntries: map[string][]string{"TEST-LIST": {"domain:example.com", "full:www.example.com:@cn"}},
		},
		{
			name:        "windows line endings",
			content:     "example.com\r\nfull:www.example.com @cn\r\n",
			wantEntries: map[string][]string{"TEST-LIST": {"domain:example.com", "full:www.example.com:@cn"}},
		},
		{
			name:        "no trailing newline",
			content:     "example.com\nexample.org",
			wantEntries: map[string][]string{"TEST-LIST": {"domain:example.com", "domain:example.org"}},
		},
		{
			name:    "affiliations",
			content: "example.com @ads &ads-list\nfull:www.example.org &ads-list &other\nexample.net\n",
			wantEntries: map[string][]string{
				"TEST-LIST": {"domain:example.com:@ads", "full:www.example.org", "domain:example.net"},
				"ADS-LIST":  {"domain:example.com:@ads", "full:www.example.org"},
				"OTHER":     {"full:www.example.org"},
			},
		},
		{
			name:        "inclusions",
			content:     "include:other\nexample.com\ninclude:another @ads @-cn\n",
			wantEntries: map[string][]string{"TEST-LIST": {"domain:example.com"}},
			wantIncs:    []Inclusion{{Source: "OTHER"}, {Source: "ANOTHER", MustAttrs: []string{"ads"}, BanAttrs: []string{"cn"}}},
		},
		{name: "missing file", noFile: true, wantErr: "test-list", wantErrIs: fs.ErrNotExist},
		{
			name:    "invalid rule",
			content: "example.com\n\n# Comment\nexa_mple.com\nexample.org\n",
			wantErr: `at line 4: invalid domain: "exa_mple.com"`,
		},
		{
			name:    "invalid inclusion",
			content: "example.com\ninclude:other_list\n",
			wantErr: `at line 2: invalid included list name: "OTHER_LIST"`,
		},
		{name: "unknown rule type", content: "prefix:example.com\n", wantErr: `at line 1: unknown rule type: "prefix"`},
		{name: "rule without value", content: "full: # Nothing\n", wantErr: "at line 1: empty domain rule"},
		{name: "inclusion without list", content: "include:\n", wantErr: "at line 1: empty inclusion"},
		{
			name:      "overlong line",
			content:   "example.com\n" + strings.Repeat("a", bufio.MaxScanTokenSize) + "\n",
			wantErr:   "at line 2: ",
			wantErrIs: bufio.ErrTooLong,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "test-list")
			if !tc.noFile {
				if err := os.WriteFile(path, []byte(tc.content), 0644); err != nil {
					t.Fatalf("failed to write the list: %v", err)
				}
			}
			p := &Processor{parsedListByName: make(map[string]*ParsedList)}
			err := p.loadData("TEST-LIST", path)
			assertErr(t, err, tc.wantErr)
			if tc.wantErrIs != nil && !errors.Is(err, tc.wantErrIs) {
				t.Errorf("loadData() error = %v, want it to be %v", err, tc.wantErrIs)
			}
			if tc.wantErr != "" {
				if !strings.Contains(err.Error(), "test-list") {
					t.Errorf("loadData() error = %v, want it to name the file", err)
				}
				return
			}

			gotEntries := make(map[string][]string, len(p.parsedListByName))
			for name, pl := range p.parsedListByName {
				gotEntries[name] = plains(pl.Entries)
			}
			if !maps.EqualFunc(gotEntries, tc.wantEntries, slices.Equal[[]string]) {
				t.Errorf("loadData() entries = %v, want %v", gotEntries, tc.wantEntries)
			}
			gotIncs := p.parsedListByName["TEST-LIST"].Inclusions
			equal := slices.EqualFunc(gotIncs, tc.wantIncs, func(got *Inclusion, want Inclusion) bool {
				return got.Source == want.Source && slices.Equal(got.MustAttrs, want.MustAttrs) && slices.Equal(got.BanAttrs, want.BanAttrs)
			})
			if !equal {
				t.Errorf("loadData() inclusions = %v, want %v", plainIncs(gotIncs), tc.wantIncs)
			}
		})
	}
}

// plainIncs dereferences inclusions, so that they are readable when printed.
func plainIncs(incs []*Inclusion) []Inclusion {
	result := make([]Inclusion, 0, len(incs))
	for _, inc := range incs {
		result = append(result, *inc)
	}
	return result
}

func TestIsMatchAttrFilters(t *testing.T) {
	testCases := []struct {
		name  string
		attrs []string
		must  []string
		ban   []string
		want  bool
	}{
		{name: "no attr and no filter", want: true},
		{name: "no attr and must filter", must: []string{"ads"}, want: false},
		{name: "no attr and ban filter", ban: []string{"ads"}, want: true},
		{name: "no attr and both filters", must: []string{"cn"}, ban: []string{"ads"}, want: false},
		{name: "attrs and no filter", attrs: []string{"ads", "cn"}, want: true},
		{name: "has the must attr", attrs: []string{"ads", "cn"}, must: []string{"cn"}, want: true},
		{name: "has all the must attrs", attrs: []string{"ads", "cn"}, must: []string{"cn", "ads"}, want: true},
		{name: "lacks the must attr", attrs: []string{"ads"}, must: []string{"cn"}, want: false},
		{name: "lacks one of the must attrs", attrs: []string{"ads"}, must: []string{"ads", "cn"}, want: false},
		{name: "has no ban attr", attrs: []string{"ads"}, ban: []string{"cn"}, want: true},
		{name: "has the ban attr", attrs: []string{"ads", "cn"}, ban: []string{"cn"}, want: false},
		{name: "has one of the ban attrs", attrs: []string{"ads"}, ban: []string{"cn", "ads"}, want: false},
		{name: "has the must attr and no ban attr", attrs: []string{"ads"}, must: []string{"ads"}, ban: []string{"cn"}, want: true},
		{name: "has the must attr and the ban attr", attrs: []string{"ads", "cn"}, must: []string{"ads"}, ban: []string{"cn"}, want: false},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			entry := &Entry{Attrs: tc.attrs}
			filter := &Inclusion{MustAttrs: tc.must, BanAttrs: tc.ban}
			if got := isMatchAttrFilters(entry, filter); got != tc.want {
				t.Errorf("isMatchAttrFilters(%v, must %v, ban %v) = %v, want %v", tc.attrs, tc.must, tc.ban, got, tc.want)
			}
		})
	}
}

func TestPolishList(t *testing.T) {
	testCases := []struct {
		name  string
		rules []string // Lines of a data file
		want  []string
	}{
		{name: "no rules", want: []string{}},
		{
			name: "mixed rules",
			rules: []string{
				"domain:example.com @cn",
				"domain:sub.example.com",      // Redundant, no attribute
				"full:www.example.com @cn",    // Redundant, same attribute
				"full:example.com",            // Redundant, no attribute
				"full:example.org",            // Kept, no parent domain rule
				"domain:ads.example.com @ads", // Kept, different attribute
				"keyword:example",
			},
			want: []string{"domain:ads.example.com:@ads", "domain:example.com:@cn", "full:example.org", "keyword:example"},
		},
		{
			name:  "sorted",
			rules: []string{"regexp:^b$", "keyword:b", "full:c.example", "b.example", "regexp:^a$", "a.example @cn", "a.example @ads"},
			want:  []string{"domain:a.example:@ads", "domain:a.example:@cn", "domain:b.example", "full:c.example", "keyword:b", "regexp:^a$", "regexp:^b$"},
		},
		{
			name:  "subdomains of any depth are redundant",
			rules: []string{"a.example.com", "c.b.a.example.com", "example.com", "full:d.c.example.com"},
			want:  []string{"domain:example.com"},
		},
		{
			name:  "domain overrides full of the same name",
			rules: []string{"full:example.com", "example.com"},
			want:  []string{"domain:example.com"},
		},
		{
			name:  "full does not make subdomains redundant",
			rules: []string{"full:example.com", "full:www.example.com", "sub.example.com"},
			want:  []string{"domain:sub.example.com", "full:example.com", "full:www.example.com"},
		},
		{
			name:  "parents are matched by whole labels",
			rules: []string{"example.com", "notexample.com", "full:myexample.com", "example.com.cn"},
			want:  []string{"domain:example.com", "domain:example.com.cn", "domain:notexample.com", "full:myexample.com"},
		},
		{
			name:  "top level domain",
			rules: []string{"cn", "example.cn", "full:www.example.com.cn", "example.com"},
			want:  []string{"domain:cn", "domain:example.com"},
		},
		{
			name:  "keyword and regexp are always kept",
			rules: []string{"example.com", "keyword:www.example.com", `regexp:^www\.example\.com$`},
			want:  []string{"domain:example.com", "keyword:www.example.com", `regexp:^www\.example\.com$`},
		},
		{
			name: "parent with attrs covers subdomains with the same attrs or none",
			rules: []string{
				"example.com @ads @cn",
				"a.example.com",
				"b.example.com @cn @ads",
				"full:c.b.example.com @ads @cn",
				"full:example.com @ads @cn",
			},
			want: []string{"domain:example.com:@ads,@cn"},
		},
		{
			name:  "subdomain with attrs is kept under parent without attr",
			rules: []string{"example.com", "a.example.com @ads", "full:example.com @cn"},
			want:  []string{"domain:a.example.com:@ads", "domain:example.com", "full:example.com:@cn"},
		},
		{
			name:  "subdomain with attrs is kept under parent with other attrs",
			rules: []string{"example.com @cn", "a.example.com @ads", "b.example.com @ads @cn", "full:example.com @ads"},
			want:  []string{"domain:a.example.com:@ads", "domain:b.example.com:@ads,@cn", "domain:example.com:@cn", "full:example.com:@ads"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			roughMap := make(map[string]*Entry, len(tc.rules))
			for _, entry := range loadEntries(t, tc.rules...) {
				roughMap[entry.Plain] = entry
			}
			assertPlains(t, "polishList", polishList(roughMap), tc.want)
		})
	}
}

func TestResolveList(t *testing.T) {
	testCases := []struct {
		name       string
		lists      map[string]string   // Content of data files by name
		want       map[string][]string // Final entries of all the lists by list name
		wantOutput []string
	}{
		{
			name:  "single list",
			lists: map[string]string{"example": "example.org\nexample.com\nwww.example.com\nexample.org\n"},
			want:  map[string][]string{"EXAMPLE": {"domain:example.com", "domain:example.org"}},
		},
		{
			// Selective inclusion must not lose rules which are redundant in
			// the source list only.
			name: "selective inclusion",
			lists: map[string]string{
				"source": "domain:example.com @cn\nfull:mail.example.com\ndomain:sub.example.com\ndomain:example.org @ads\n",
				"banned": "include:source @-cn\n",
				"must":   "include:source @ads\n",
				"full":   "include:source\n",
			},
			want: map[string][]string{
				"SOURCE": {"domain:example.com:@cn", "domain:example.org:@ads"},
				"FULL":   {"domain:example.com:@cn", "domain:example.org:@ads"},
				"MUST":   {"domain:example.org:@ads"},
				"BANNED": {"domain:example.org:@ads", "domain:sub.example.com", "full:mail.example.com"},
			},
		},
		{
			name: "must and ban filters",
			lists: map[string]string{
				"source":     "a.example @ads\nb.example @ads @cn\nc.example @cn\nd.example\n",
				"ads":        "include:source @ads\n",
				"ads-and-cn": "include:source @ads @cn\n",
				"ads-not-cn": "include:source @ads @-cn\n",
				"not-ads":    "include:source @-ads\n",
			},
			want: map[string][]string{
				"SOURCE":     {"domain:a.example:@ads", "domain:b.example:@ads,@cn", "domain:c.example:@cn", "domain:d.example"},
				"ADS":        {"domain:a.example:@ads", "domain:b.example:@ads,@cn"},
				"ADS-AND-CN": {"domain:b.example:@ads,@cn"},
				"ADS-NOT-CN": {"domain:a.example:@ads"},
				"NOT-ADS":    {"domain:c.example:@cn", "domain:d.example"},
			},
		},
		{
			name: "nested inclusions",
			lists: map[string]string{
				"a": "include:b\na.example\n",
				"b": "b.example\ninclude:c\n",
				"c": "c.example\n",
			},
			want: map[string][]string{
				"A": {"domain:a.example", "domain:b.example", "domain:c.example"},
				"B": {"domain:b.example", "domain:c.example"},
				"C": {"domain:c.example"},
			},
		},
		{
			name: "list included more than once",
			lists: map[string]string{
				"a": "include:b\ninclude:c\ninclude:d @-ads\n",
				"b": "include:d\nb.example\n",
				"c": "include:d\nc.example\n",
				"d": "d.example\nfull:ads.d.example @ads\n",
			},
			want: map[string][]string{
				"A": {"domain:b.example", "domain:c.example", "domain:d.example", "full:ads.d.example:@ads"},
				"B": {"domain:b.example", "domain:d.example", "full:ads.d.example:@ads"},
				"C": {"domain:c.example", "domain:d.example", "full:ads.d.example:@ads"},
				"D": {"domain:d.example", "full:ads.d.example:@ads"},
			},
		},
		{
			name: "rules made redundant by an inclusion",
			lists: map[string]string{
				"a": "www.example.com\nfull:example.com\ninclude:b\n",
				"b": "example.com\n",
			},
			want: map[string][]string{
				"A": {"domain:example.com"},
				"B": {"domain:example.com"},
			},
		},
		{
			name: "affiliations",
			lists: map[string]string{
				"a": "example.com &b\nexample.org &b &c\n",
				"c": "include:b\nexample.net\n",
			},
			want: map[string][]string{
				"A": {"domain:example.com", "domain:example.org"},
				"B": {"domain:example.com", "domain:example.org"},
				"C": {"domain:example.com", "domain:example.net", "domain:example.org"},
			},
		},
		{
			name: "empty lists",
			lists: map[string]string{
				"empty":    "# No rules yet\n",
				"filtered": "include:source @ads\n",
				"source":   "include:empty\nexample.com\n",
			},
			want: map[string][]string{
				"EMPTY":    nil,
				"FILTERED": nil,
				"SOURCE":   {"domain:example.com"},
			},
			wantOutput: []string{`[Warn] ignore empty list "EMPTY"`, `[Warn] ignore empty list "FILTERED"`},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p := loadLists(t, tc.lists)
			if got, want := slices.Sorted(maps.Keys(p.parsedListByName)), slices.Sorted(maps.Keys(tc.want)); !slices.Equal(got, want) {
				t.Fatalf("lists = %v, want %v", got, want)
			}
			output := captureStdout(t, func() {
				for name, want := range tc.want {
					pl, err := p.resolveList(name)
					if err != nil {
						t.Errorf("resolveList(%q) got unexpected error: %v", name, err)
						continue
					}
					assertPlains(t, name, pl.FinalEntries, want)
				}
			})
			assertOutput(t, output, tc.wantOutput)
			// Lists resolved as inclusions of the others must be the same
			for name, want := range tc.want {
				assertList(t, p, name, want)
			}
		})
	}
}

func TestResolveListErrors(t *testing.T) {
	testCases := []struct {
		name    string
		lists   map[string]string // Content of data files by name
		resolve string
		wantErr string
	}{
		{name: "unknown list", resolve: "MISSING", wantErr: `list "MISSING" not found`},
		{
			name:    "inclusion of unknown list",
			lists:   map[string]string{"a": "example.com\ninclude:missing\n"},
			resolve: "A",
			wantErr: `failed to resolve inclusion "MISSING": list "MISSING" not found`,
		},
		{
			name:    "circular inclusion",
			lists:   map[string]string{"first": "domain:example.com\ninclude:second\n", "second": "include:first\n"},
			resolve: "FIRST",
			wantErr: `circular inclusion in: "FIRST"`,
		},
		{
			name:    "inclusion of itself",
			lists:   map[string]string{"a": "include:a\n"},
			resolve: "A",
			wantErr: `circular inclusion in: "A"`,
		},
		{
			name:    "indirect circular inclusion",
			lists:   map[string]string{"a": "include:b\n", "b": "include:c\n", "c": "include:a\n"},
			resolve: "A",
			wantErr: `circular inclusion in: "A"`,
		},
		{
			name:    "inclusion of circular lists",
			lists:   map[string]string{"a": "include:b\n", "b": "include:c\n", "c": "include:b\n"},
			resolve: "A",
			wantErr: `circular inclusion in: "B"`,
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			p := loadLists(t, tc.lists)
			// A failure must not change the result of the next attempt
			for range 2 {
				pl, err := p.resolveList(tc.resolve)
				assertErr(t, err, tc.wantErr)
				if pl != nil {
					t.Errorf("resolveList(%q) = %+v, want nil", tc.resolve, pl)
				}
			}
		})
	}
}

func TestRun(t *testing.T) {
	// Data files shared by the test cases, and what they are built into
	data := map[string]string{
		"data/ads":     "full:ads.example.com @ads &example\nkeyword:adservice\n",
		"data/cn":      "include:example @cn\nexample.cn\n",
		"data/empty":   "# No rules yet\n",
		"data/example": "example.com\nwww.example.com\nfull:cn.example.com @cn\nregexp:^example[0-9]\\.com$\n",
	}
	const (
		adsList     = `ADS: Full:ads.example.com@ads Plain:adservice`
		cnList      = `CN: RootDomain:example.cn Full:cn.example.com@cn`
		exampleList = `EXAMPLE: RootDomain:example.com Full:ads.example.com@ads Full:cn.example.com@cn Regex:^example[0-9]\.com$`
		cnTxt       = "domain:example.cn\nfull:cn.example.com:@cn\n"
		exampleTxt  = "domain:example.com\nfull:ads.example.com:@ads\nfull:cn.example.com:@cn\nregexp:^example[0-9]\\.com$\n"
	)
	allLists := []string{adsList, cnList, exampleList}
	withData := func(files map[string]string) map[string]string {
		result := maps.Clone(data)
		maps.Copy(result, files)
		return result
	}

	testCases := []struct {
		name        string
		files       map[string]string // Files by path relative to a temporary directory, defaults to data
		dataPath    string            // Relative to the temporary directory, defaults to "data"
		outputDir   string            // Relative to the temporary directory, defaults to "out"
		outputName  string            // Defaults to "dlc.dat"
		datProfile  string            // Relative to the temporary directory
		exportLists string
		wantErr     string
		wantDats    map[string][]string // Lists of the generated dats by file name
		wantTxts    map[string]string   // Content of the exported lists by file name
		wantOutput  []string
	}{
		{
			name:       "default",
			wantDats:   map[string][]string{"dlc.dat": allLists},
			wantOutput: []string{`[Warn] ignore empty list "EMPTY"`},
		},
		{
			name:       "output name and directory",
			outputDir:  "out/nested/dir",
			outputName: "Custom.DAT",
			wantDats:   map[string][]string{"custom.dat": allLists},
		},
		{
			name: "nested data directories",
			files: map[string]string{
				"data/a/example":   "example.com\n",
				"data/b/example":   "example.org\n",
				"data/b/c/another": "include:example\n",
			},
			wantDats: map[string][]string{"dlc.dat": {
				"ANOTHER: RootDomain:example.com RootDomain:example.org",
				"EXAMPLE: RootDomain:example.com RootDomain:example.org",
			}},
		},
		{
			name:        "export lists",
			exportLists: " CN ,, example,empty,missing ",
			wantDats:    map[string][]string{"dlc.dat": allLists},
			wantTxts:    map[string]string{"cn.txt": cnTxt, "example.txt": exampleTxt},
			wantOutput: []string{
				`[Warn] list "empty" does not exist or is empty`,
				`[Warn] list "missing" does not exist or is empty`,
			},
		},
		{
			name: "dat profile",
			files: withData(map[string]string{"profile.json": `[
				{"name": "all.dat", "mode": "all"},
				{"name": "allow.dat", "mode": "allowlist", "lists": ["cn", "ADS"]},
				{"name": "deny.dat", "mode": "denylist", "lists": ["ads", "missing"]}
			]`}),
			datProfile: "profile.json",
			wantDats: map[string][]string{
				"all.dat":   allLists,
				"allow.dat": {adsList, cnList},
				"deny.dat":  {cnList, exampleList},
			},
			wantOutput: []string{`[Warn] list "missing" not found in denylist task "deny.dat"`},
		},
		{
			name: "dat which cannot be generated",
			files: withData(map[string]string{"profile.json": `[
				{"name": "bad.dat", "mode": "allowlist", "lists": ["missing"]},
				{"name": "good.dat", "mode": "all"}
			]`}),
			datProfile: "profile.json",
			wantErr:    "1 output file(s) failed to be generated",
			wantDats:   map[string][]string{"good.dat": allLists},
			wantOutput: []string{`[Error] failed to assembleDat "bad.dat": list "missing" not found for allowlist task`},
		},
		{
			name:        "list which cannot be exported",
			files:       withData(map[string]string{"out/cn.txt/": ""}),
			exportLists: "cn,example",
			wantErr:     "1 output file(s) failed to be generated",
			wantDats:    map[string][]string{"dlc.dat": allLists},
			wantTxts:    map[string]string{"example.txt": exampleTxt},
			wantOutput:  []string{`[Error] failed to write list "cn"`},
		},
		{
			name:       "invalid dat profile",
			files:      withData(map[string]string{"profile.json": `[{"name": "a.dat", "mode": "blocklist"}]`}),
			datProfile: "profile.json",
			wantErr:    `task[0] "a.dat": invalid mode "blocklist"`,
		},
		{name: "missing dat profile", datProfile: "profile.json", wantErr: "failed to loadTasks"},
		{name: "missing data path", dataPath: "missing", wantErr: "failed to loadData"},
		{
			name:    "invalid list name",
			files:   map[string]string{"data/bad_name": "example.com\n"},
			wantErr: `failed to loadData: invalid list name: "BAD_NAME"`,
		},
		{
			name:    "invalid rule",
			files:   map[string]string{"data/example": "example.com\nexa_mple.com\n"},
			wantErr: `at line 2: invalid domain: "exa_mple.com"`,
		},
		{
			name:    "inclusion of unknown list",
			files:   map[string]string{"data/example": "include:missing\n"},
			wantErr: `failed to resolveList "EXAMPLE": failed to resolve inclusion "MISSING": list "MISSING" not found`,
		},
		{
			name:    "circular inclusion",
			files:   map[string]string{"data/a": "include:b\n", "data/b": "include:a\n"},
			wantErr: "circular inclusion in",
		},
		{
			name:      "output directory which cannot be created",
			files:     withData(map[string]string{"blocker": "Not a directory"}),
			outputDir: "blocker/out",
			wantErr:   "failed to create output directory",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			files := tc.files
			if files == nil {
				files = data
			}
			writeTree(t, root, files)
			setFlag(t, dataPath, filepath.Join(root, cmp.Or(tc.dataPath, "data")))
			setFlag(t, outputDir, filepath.Join(root, cmp.Or(tc.outputDir, "out")))
			setFlag(t, outputName, cmp.Or(tc.outputName, "dlc.dat"))
			setFlag(t, exportLists, tc.exportLists)
			profile := ""
			if tc.datProfile != "" {
				profile = filepath.Join(root, tc.datProfile)
			}
			setFlag(t, datProfile, profile)

			var err error
			output := captureStdout(t, func() { err = run() })
			assertErr(t, err, tc.wantErr)
			assertOutput(t, output, tc.wantOutput)

			wantFiles := slices.Sorted(maps.Keys(tc.wantDats))
			wantFiles = slices.AppendSeq(wantFiles, maps.Keys(tc.wantTxts))
			slices.Sort(wantFiles)
			if gotFiles := listFiles(t, *outputDir); !slices.Equal(gotFiles, wantFiles) {
				t.Fatalf("generated files = %v, want %v", gotFiles, wantFiles)
			}
			for name, want := range tc.wantDats {
				if got := readDat(t, filepath.Join(*outputDir, name)); !slices.Equal(got, want) {
					t.Errorf("lists of %q = %q, want %q", name, got, want)
				}
			}
			for name, want := range tc.wantTxts {
				got, err := os.ReadFile(filepath.Join(*outputDir, name))
				if err != nil {
					t.Fatalf("failed to read the exported list: %v", err)
				}
				if string(got) != want {
					t.Errorf("content of %q = %q, want %q", name, got, want)
				}
			}
		})
	}
}

func TestMainFunc(t *testing.T) {
	testCases := []struct {
		name       string
		content    string // Content of the only data file
		wantExit   []int  // Codes osExit has been called with
		wantFiles  []string
		wantOutput []string
	}{
		{name: "success", content: "example.com\n", wantFiles: []string{"example.txt", "main.dat"}},
		{
			name:       "fatal error",
			content:    "exa_mple.com\n",
			wantExit:   []int{1},
			wantOutput: []string{"[Fatal] critical error: failed to loadData"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, map[string]string{"data/example": tc.content})
			// Restore everything main changes when the test ends
			for _, target := range []*string{dataPath, outputName, outputDir, datProfile, exportLists} {
				setFlag(t, target, *target)
			}
			origArgs, origExit := os.Args, osExit
			t.Cleanup(func() { os.Args, osExit = origArgs, origExit })
			os.Args = []string{
				"domain-list-community",
				"--datapath=" + filepath.Join(root, "data"),
				"--outputdir=" + filepath.Join(root, "out"),
				"--outputname=Main.dat",
				"--exportlists=example",
			}
			var gotExit []int
			osExit = func(code int) { gotExit = append(gotExit, code) }

			output := captureStdout(t, main)
			if !slices.Equal(gotExit, tc.wantExit) {
				t.Errorf("exit codes = %v, want %v", gotExit, tc.wantExit)
			}
			assertOutput(t, output, tc.wantOutput)
			if gotFiles := listFiles(t, filepath.Join(root, "out")); !slices.Equal(gotFiles, tc.wantFiles) {
				t.Errorf("generated files = %v, want %v", gotFiles, tc.wantFiles)
			}
		})
	}
}
