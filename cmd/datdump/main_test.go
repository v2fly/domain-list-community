package main

import (
	"cmp"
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

// assertFiles fails the test if the regular files in dir are not the wanted
// ones, which are given as their content by name.
func assertFiles(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	var gotNames []string
	entries, _ := os.ReadDir(dir) // Nothing can be in a directory which does not exist
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			gotNames = append(gotNames, entry.Name())
		}
	}
	if wantNames := slices.Sorted(maps.Keys(want)); !slices.Equal(gotNames, wantNames) {
		t.Fatalf("exported files = %v, want %v", gotNames, wantNames)
	}
	for name, wantContent := range want {
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("failed to read the exported file: %v", err)
		}
		if string(got) != wantContent {
			t.Errorf("content of %q = %q, want %q", name, got, wantContent)
		}
	}
}

// newDomain returns a rule with the attributes.
func newDomain(typ router.Domain_Type, value string, attrs ...string) *router.Domain {
	domain := &router.Domain{Type: typ, Value: value}
	for _, attr := range attrs {
		domain.Attribute = append(domain.Attribute, &router.Domain_Attribute{
			Key:        attr,
			TypedValue: &router.Domain_Attribute_BoolValue{BoolValue: true},
		})
	}
	return domain
}

// testSites returns the lists most of the tests work on. They are exported as
// cnYml and exampleYml one by one, and as allYml all together.
func testSites() []*router.GeoSite {
	return []*router.GeoSite{
		{CountryCode: "CN", Domain: []*router.Domain{
			newDomain(router.Domain_RootDomain, "example.cn"),
			newDomain(router.Domain_Full, "www.example.com", "cn"),
		}},
		{CountryCode: "EXAMPLE", Domain: []*router.Domain{
			newDomain(router.Domain_RootDomain, "example.com", "ads", "cn"),
			newDomain(router.Domain_Plain, "example"),
			newDomain(router.Domain_Regex, `^example[0-9]\.com$`),
		}},
	}
}

const (
	cnYml = `"cn":
  - "domain:example.cn"
  - "full:www.example.com:@cn"
`
	exampleYml = `"example":
  - "domain:example.com:@ads,@cn"
  - "keyword:example"
  - "regexp:^example[0-9]\\.com$"
`
	allYml = `lists:
  - name: "cn"
    length: 2
    rules:
      - "domain:example.cn"
      - "full:www.example.com:@cn"
  - name: "example"
    length: 3
    rules:
      - "domain:example.com:@ads,@cn"
      - "keyword:example"
      - "regexp:^example[0-9]\\.com$"
`
)

// Lists which cannot be exported
var (
	emptySite = &router.GeoSite{CountryCode: "EMPTY"}
	badSite   = &router.GeoSite{CountryCode: "BAD", Domain: []*router.Domain{
		newDomain(router.Domain_Full, "www.example.com"),
		newDomain(router.Domain_Type(99), "example.com"), // Unknown rule type
	}}
)

// writeDat writes a dat file made of the sites.
func writeDat(t *testing.T, path string, sites []*router.GeoSite) {
	t.Helper()
	data, err := proto.Marshal(&router.GeoSiteList{Entry: sites})
	if err != nil {
		t.Fatalf("failed to marshal the dat: %v", err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatalf("failed to write the dat: %v", err)
	}
}

// loadSites returns the sites as they are loaded from a dat file.
func loadSites(t *testing.T, sites []*router.GeoSite) *GeoSites {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dlc.dat")
	writeDat(t, path, sites)
	gs, err := loadGeosite(path)
	if err != nil {
		t.Fatalf("loadGeosite() got unexpected error: %v", err)
	}
	return gs
}

func TestLoadGeosite(t *testing.T) {
	testCases := []struct {
		name      string
		sites     []*router.GeoSite
		noFile    bool
		truncated bool
		wantIdx   map[string]int
		wantErr   string
	}{
		{name: "lists", sites: testSites(), wantIdx: map[string]int{"CN": 0, "EXAMPLE": 1}},
		{
			name:    "list names in lower case",
			sites:   []*router.GeoSite{{CountryCode: "example"}, {CountryCode: "Geolocation-!cn"}},
			wantIdx: map[string]int{"EXAMPLE": 0, "GEOLOCATION-!CN": 1},
		},
		{name: "missing file", noFile: true, wantErr: "failed to read geosite file"},
		{name: "truncated file", sites: testSites(), truncated: true, wantErr: "failed to unmarshal"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "dlc.dat")
			if !tc.noFile {
				writeDat(t, path, tc.sites)
			}
			if tc.truncated {
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("failed to read the dat: %v", err)
				}
				if err := os.WriteFile(path, data[:len(data)-1], 0644); err != nil {
					t.Fatalf("failed to truncate the dat: %v", err)
				}
			}

			gs, err := loadGeosite(path)
			assertErr(t, err, tc.wantErr)
			if tc.wantErr != "" {
				if gs != nil {
					t.Errorf("loadGeosite() = %+v, want nil", gs)
				}
				return
			}
			equal := slices.EqualFunc(gs.Sites, tc.sites, func(got, want *router.GeoSite) bool {
				return proto.Equal(got, want)
			})
			if !equal {
				t.Errorf("loadGeosite() sites = %v, want %v", gs.Sites, tc.sites)
			}
			if !maps.Equal(gs.SiteIdx, tc.wantIdx) {
				t.Errorf("loadGeosite() index = %v, want %v", gs.SiteIdx, tc.wantIdx)
			}
		})
	}
}

func TestDomain2Builder(t *testing.T) {
	testCases := []struct {
		name    string
		domain  *router.Domain
		want    string
		wantErr string
	}{
		{name: "domain", domain: newDomain(router.Domain_RootDomain, "example.com"), want: "domain:example.com"},
		{name: "full", domain: newDomain(router.Domain_Full, "www.example.com"), want: "full:www.example.com"},
		{name: "keyword", domain: newDomain(router.Domain_Plain, "example"), want: "keyword:example"},
		{name: "regexp", domain: newDomain(router.Domain_Regex, `^example\.com$`), want: `regexp:^example\.com$`},
		{name: "attribute", domain: newDomain(router.Domain_Full, "www.example.com", "cn"), want: "full:www.example.com:@cn"},
		{name: "attributes", domain: newDomain(router.Domain_RootDomain, "example.com", "ads", "cn"), want: "domain:example.com:@ads,@cn"},
		{name: "unknown rule type", domain: newDomain(router.Domain_Type(99), "example.com", "cn"), wantErr: "invalid rule type: 99"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			err := domain2Builder(tc.domain, &b)
			assertErr(t, err, tc.wantErr)
			if got := b.String(); got != tc.want {
				t.Errorf("domain2Builder() wrote %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExportSite(t *testing.T) {
	testCases := []struct {
		name      string
		list      string
		outputDir string // Relative to a temporary directory
		want      map[string]string
		wantErr   string
	}{
		{name: "list", list: "cn", want: map[string]string{"cn.yml": cnYml}},
		{name: "list with all the rule types", list: "example", want: map[string]string{"example.yml": exampleYml}},
		{name: "unknown list", list: "missing", wantErr: `list "missing" does not exist`},
		{name: "empty list", list: "empty", wantErr: `list "empty" is empty`},
		{name: "unknown rule type", list: "bad", wantErr: "invalid rule type: 99"},
		{name: "missing output directory", list: "cn", outputDir: "missing", wantErr: "cn.yml"},
	}
	gs := loadSites(t, append(testSites(), emptySite, badSite))
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			setFlag(t, outputDir, filepath.Join(dir, tc.outputDir))

			err := exportSite(tc.list, gs)
			assertErr(t, err, tc.wantErr)
			if tc.wantErr == "" {
				assertFiles(t, dir, tc.want)
			}
		})
	}
}

func TestExportAll(t *testing.T) {
	testCases := []struct {
		name      string
		sites     []*router.GeoSite
		outputDir string // Relative to a temporary directory
		want      map[string]string
		wantErr   string
	}{
		{name: "lists", sites: testSites(), want: map[string]string{"all.yml": allYml}},
		{name: "unknown rule type", sites: append(testSites(), badSite), wantErr: "invalid rule type: 99"},
		{name: "missing output directory", sites: testSites(), outputDir: "missing", wantErr: "all.yml"},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			setFlag(t, outputDir, filepath.Join(dir, tc.outputDir))

			err := exportAll("all.yml", loadSites(t, tc.sites))
			assertErr(t, err, tc.wantErr)
			if tc.wantErr == "" {
				assertFiles(t, dir, tc.want)
			}
		})
	}
}

func TestRun(t *testing.T) {
	testCases := []struct {
		name        string
		noInput     bool
		dirs        []string // Directories to create, relative to a temporary directory
		outputDir   string   // Relative to the temporary directory, defaults to "out"
		exportLists string
		wantErr     string
		wantFiles   map[string]string
		wantOutput  []string
	}{
		{name: "all lists by default", wantFiles: map[string]string{"dlc.dat_plain.yml": allYml}},
		{name: "all lists", exportLists: "_ALL_", wantFiles: map[string]string{"dlc.dat_plain.yml": allYml}},
		{
			name:        "selected lists",
			exportLists: " cn ,, example ",
			wantFiles:   map[string]string{"cn.yml": cnYml, "example.yml": exampleYml},
		},
		{
			name:        "selected lists and all lists",
			outputDir:   "out/nested/dir",
			exportLists: "cn,_all_",
			wantFiles:   map[string]string{"cn.yml": cnYml, "dlc.dat_plain.yml": allYml},
		},
		{
			name:        "list which cannot be exported",
			exportLists: "missing,cn",
			wantErr:     "1 list(s) failed to be exported",
			wantFiles:   map[string]string{"cn.yml": cnYml},
			wantOutput:  []string{`[Error] failed to exportSite: list "missing" does not exist`},
		},
		{
			name:        "all lists which cannot be exported",
			dirs:        []string{"out/dlc.dat_plain.yml"},
			exportLists: "_all_,cn",
			wantErr:     "1 list(s) failed to be exported",
			wantFiles:   map[string]string{"cn.yml": cnYml},
			wantOutput:  []string{"[Error] failed to exportAll"},
		},
		{name: "missing input", noInput: true, wantErr: "failed to loadGeosite"},
		{
			name:      "output directory which cannot be created",
			outputDir: "dlc.dat/out", // Below the input, which is a file
			wantErr:   "failed to create output directory",
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			input := filepath.Join(root, "dlc.dat")
			if !tc.noInput {
				writeDat(t, input, testSites())
			}
			for _, dir := range tc.dirs {
				if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(dir)), 0755); err != nil {
					t.Fatalf("failed to create directory %q: %v", dir, err)
				}
			}
			setFlag(t, inputData, input)
			setFlag(t, outputDir, filepath.Join(root, filepath.FromSlash(cmp.Or(tc.outputDir, "out"))))
			setFlag(t, exportLists, tc.exportLists)

			var err error
			output := captureStdout(t, func() { err = run() })
			assertErr(t, err, tc.wantErr)
			assertOutput(t, output, tc.wantOutput)
			assertFiles(t, *outputDir, tc.wantFiles)
		})
	}
}

func TestMainFunc(t *testing.T) {
	testCases := []struct {
		name       string
		noInput    bool
		wantExit   []int // Codes osExit has been called with
		wantFiles  map[string]string
		wantOutput []string
	}{
		{name: "success", wantFiles: map[string]string{"cn.yml": cnYml}},
		{
			name:       "fatal error",
			noInput:    true,
			wantExit:   []int{1},
			wantOutput: []string{"[Fatal] critical error: failed to loadGeosite"},
		},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			input := filepath.Join(root, "dlc.dat")
			if !tc.noInput {
				writeDat(t, input, testSites())
			}
			// Restore everything main changes when the test ends
			for _, target := range []*string{inputData, outputDir, exportLists} {
				setFlag(t, target, *target)
			}
			origArgs, origExit := os.Args, osExit
			t.Cleanup(func() { os.Args, osExit = origArgs, origExit })
			os.Args = []string{
				"datdump",
				"--inputdata=" + input,
				"--outputdir=" + filepath.Join(root, "out"),
				"--exportlists=cn",
			}
			var gotExit []int
			osExit = func(code int) { gotExit = append(gotExit, code) }

			output := captureStdout(t, main)
			if !slices.Equal(gotExit, tc.wantExit) {
				t.Errorf("exit codes = %v, want %v", gotExit, tc.wantExit)
			}
			assertOutput(t, output, tc.wantOutput)
			assertFiles(t, filepath.Join(root, "out"), tc.wantFiles)
		})
	}
}
