package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/v2fly/domain-list-community/internal/dlc"
	router "github.com/v2fly/v2ray-core/v5/app/router/routercommon"
	"google.golang.org/protobuf/proto"
)

var (
	dataPath    = flag.String("datapath", "./data", "Path to your custom 'data' directory")
	outputName  = flag.String("outputname", "dlc.dat", "Name of the generated dat file")
	outputDir   = flag.String("outputdir", "./", "Directory to place all generated files")
	datProfile  = flag.String("datprofile", "", "Path to the config file used to assemble custom dats")
	exportLists = flag.String("exportlists", "", "Lists to be flattened and exported in plaintext format, separated by ',' comma")
)

type Entry struct {
	Type  string
	Value string
	Attrs []string
	Plain string
}

type Inclusion struct {
	Source    string
	MustAttrs []string
	BanAttrs  []string
}

type ParsedList struct {
	Inclusions []*Inclusion
	Entries    []*Entry // Entries parsed from the list itself
	// The fields below are filled in by resolveList
	Resolving    bool
	Resolved     bool
	RoughEntries map[string]*Entry // Deduplicated direct and included entries
	FinalEntries []*Entry          // Sorted entries without redundant subdomains
}

type Processor struct {
	parsedListByName map[string]*ParsedList
}

type GeoSites struct {
	Sites   []*router.GeoSite
	SiteIdx map[string]int
}

type DatTask struct {
	Name  string   `json:"name"`
	Mode  string   `json:"mode"`
	Lists []string `json:"lists"`
}

const (
	ModeAll       string = "all"
	ModeAllowlist string = "allowlist"
	ModeDenylist  string = "denylist"

	maxDomainLen int = 253 // Maximum length of a domain name
	maxLabelLen  int = 63  // Maximum length of a label of a domain name
)

func makeProtoList(listName string, entries []*Entry) *router.GeoSite {
	site := &router.GeoSite{
		CountryCode: listName,
		Domain:      make([]*router.Domain, 0, len(entries)),
	}
	for _, entry := range entries {
		pdomain := &router.Domain{Value: entry.Value}
		for _, attr := range entry.Attrs {
			pdomain.Attribute = append(pdomain.Attribute, &router.Domain_Attribute{
				Key:        attr,
				TypedValue: &router.Domain_Attribute_BoolValue{BoolValue: true},
			})
		}

		switch entry.Type {
		case dlc.RuleTypeDomain:
			pdomain.Type = router.Domain_RootDomain
		case dlc.RuleTypeRegexp:
			pdomain.Type = router.Domain_Regex
		case dlc.RuleTypeKeyword:
			pdomain.Type = router.Domain_Plain
		case dlc.RuleTypeFullDomain:
			pdomain.Type = router.Domain_Full
		}
		site.Domain = append(site.Domain, pdomain)
	}
	return site
}

func loadTasks(path string) ([]DatTask, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var tasks []DatTask
	dec := json.NewDecoder(f)
	if err := dec.Decode(&tasks); err != nil {
		return nil, fmt.Errorf("failed to decode json: %w", err)
	}
	for i, t := range tasks {
		if t.Name == "" {
			return nil, fmt.Errorf("task[%d]: name is required", i)
		}
		switch t.Mode {
		case ModeAll, ModeAllowlist, ModeDenylist:
		default:
			return nil, fmt.Errorf("task[%d] %q: invalid mode %q", i, t.Name, t.Mode)
		}
	}
	return tasks, nil
}

func (gs *GeoSites) assembleDat(task DatTask) error {
	datFileName := strings.ToLower(filepath.Base(task.Name))
	geoSiteList := new(router.GeoSiteList)

	switch task.Mode {
	case ModeAll:
		geoSiteList.Entry = gs.Sites

	case ModeAllowlist:
		allowedIdxes := make([]int, 0, len(task.Lists))
		for _, list := range task.Lists {
			if idx, ok := gs.SiteIdx[strings.ToUpper(list)]; ok {
				allowedIdxes = append(allowedIdxes, idx)
			} else {
				return fmt.Errorf("list %q not found for allowlist task", list)
			}
		}
		slices.Sort(allowedIdxes)
		allowedIdxes = slices.Compact(allowedIdxes) // Avoid duplicated lists
		allowedlen := len(allowedIdxes)
		if allowedlen == 0 {
			return fmt.Errorf("allowlist needs at least one valid list")
		}
		geoSiteList.Entry = make([]*router.GeoSite, allowedlen)
		for i, idx := range allowedIdxes {
			geoSiteList.Entry[i] = gs.Sites[idx]
		}

	case ModeDenylist:
		deniedMap := make(map[int]bool, len(task.Lists))
		for _, list := range task.Lists {
			if idx, ok := gs.SiteIdx[strings.ToUpper(list)]; ok {
				deniedMap[idx] = true
			} else {
				fmt.Printf("[Warn] list %q not found in denylist task %q\n", list, task.Name)
			}
		}
		deniedlen := len(deniedMap)
		if deniedlen == 0 {
			fmt.Printf("[Warn] nothing to deny in task %q\n", task.Name)
			geoSiteList.Entry = gs.Sites
		} else {
			geoSiteList.Entry = make([]*router.GeoSite, 0, len(gs.Sites)-deniedlen)
			for i, site := range gs.Sites {
				if !deniedMap[i] {
					geoSiteList.Entry = append(geoSiteList.Entry, site)
				}
			}
		}

	default:
		return fmt.Errorf("invalid task mode %q", task.Mode)
	}

	protoBytes, err := proto.Marshal(geoSiteList)
	if err != nil {
		return fmt.Errorf("failed to marshal: %w", err)
	}
	if err := os.WriteFile(filepath.Join(*outputDir, datFileName), protoBytes, 0644); err != nil {
		return fmt.Errorf("failed to write file %q: %w", datFileName, err)
	}
	fmt.Printf("dat %q has been generated successfully\n", datFileName)
	return nil
}

func writePlainList(listname string, entries []*Entry) error {
	file, err := os.Create(filepath.Join(*outputDir, strings.ToLower(listname)+".txt"))
	if err != nil {
		return err
	}
	defer file.Close()
	w := bufio.NewWriter(file)
	for _, entry := range entries {
		fmt.Fprintln(w, entry.Plain)
	}
	return w.Flush()
}

func parseEntry(typ, rule string) (*Entry, []string, error) {
	entry := &Entry{Type: typ}
	parts := strings.Fields(rule)
	if len(parts) == 0 {
		return entry, nil, fmt.Errorf("empty domain rule")
	}
	// Parse value
	switch entry.Type {
	case dlc.RuleTypeRegexp:
		if _, err := regexp.Compile(parts[0]); err != nil {
			return entry, nil, fmt.Errorf("invalid regexp %q: %w", parts[0], err)
		}
		entry.Value = parts[0]
	case dlc.RuleTypeDomain, dlc.RuleTypeFullDomain:
		entry.Value = strings.ToLower(parts[0])
		if !validateDomainName(entry.Value) {
			return entry, nil, fmt.Errorf("invalid domain: %q", entry.Value)
		}
	case dlc.RuleTypeKeyword:
		entry.Value = strings.ToLower(parts[0])
		if !validateDomainChars(entry.Value) {
			return entry, nil, fmt.Errorf("invalid keyword: %q", entry.Value)
		}
	default:
		return entry, nil, fmt.Errorf("unknown rule type: %q", entry.Type)
	}
	plen := len(entry.Type) + len(entry.Value) + 1

	// Parse attributes and affiliations
	var affs []string
	for _, part := range parts[1:] {
		switch part[0] {
		case '@':
			attr := strings.ToLower(part[1:])
			if !validateAttrChars(attr) {
				return entry, affs, fmt.Errorf("invalid attribute: %q", attr)
			}
			entry.Attrs = append(entry.Attrs, attr)
			plen += 2 + len(attr)
		case '&':
			aff := strings.ToUpper(part[1:])
			if !validateSiteName(aff) {
				return entry, affs, fmt.Errorf("invalid affiliation: %q", aff)
			}
			affs = append(affs, aff)
		default:
			return entry, affs, fmt.Errorf("unknown field: %q", part)
		}
	}

	slices.Sort(entry.Attrs)                  // Sort attributes
	entry.Attrs = slices.Compact(entry.Attrs) // Remove duplicated attributes
	// Formatted plain entry: type:domain.tld:@attr1,@attr2
	var plain strings.Builder
	plain.Grow(plen)
	plain.WriteString(entry.Type)
	plain.WriteByte(':')
	plain.WriteString(entry.Value)
	for i, attr := range entry.Attrs {
		if i == 0 {
			plain.WriteByte(':')
		} else {
			plain.WriteByte(',')
		}
		plain.WriteByte('@')
		plain.WriteString(attr)
	}
	entry.Plain = plain.String()
	return entry, affs, nil
}

func parseInclusion(rule string) (*Inclusion, error) {
	parts := strings.Fields(rule)
	if len(parts) == 0 {
		return nil, fmt.Errorf("empty inclusion")
	}
	inc := &Inclusion{Source: strings.ToUpper(parts[0])}
	if !validateSiteName(inc.Source) {
		return inc, fmt.Errorf("invalid included list name: %q", inc.Source)
	}

	// Parse attributes
	for _, part := range parts[1:] {
		switch part[0] {
		case '@':
			attr := strings.ToLower(part[1:])
			if battr, ok := strings.CutPrefix(attr, "-"); ok {
				if !validateAttrChars(battr) {
					return inc, fmt.Errorf("invalid ban attribute: %q", battr)
				}
				inc.BanAttrs = append(inc.BanAttrs, battr)
			} else {
				if !validateAttrChars(attr) {
					return inc, fmt.Errorf("invalid must attribute: %q", attr)
				}
				inc.MustAttrs = append(inc.MustAttrs, attr)
			}
		case '&':
			return inc, fmt.Errorf("affiliation is not allowed for inclusion")
		default:
			return inc, fmt.Errorf("unknown field: %q", part)
		}
	}
	return inc, nil
}

func validateDomainChars(domain string) bool {
	if domain == "" {
		return false
	}
	for i := range domain {
		c := domain[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// validateDomainName reports whether the domain is a valid domain name, so that
// typos like "example..com" or "-example.com" would not be silently built into
// rules which can never match any domain.
func validateDomainName(domain string) bool {
	if !validateDomainChars(domain) || len(domain) > maxDomainLen {
		return false
	}
	for label := range strings.SplitSeq(domain, ".") {
		if label == "" || len(label) > maxLabelLen || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
	}
	return true
}

func validateAttrChars(attr string) bool {
	if attr == "" {
		return false
	}
	for i := range attr {
		c := attr[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '!' {
			continue
		}
		return false
	}
	return true
}

func validateSiteName(name string) bool {
	if name == "" {
		return false
	}
	for i := range name {
		c := name[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '!' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func (p *Processor) getOrCreateParsedList(name string) *ParsedList {
	pl, exist := p.parsedListByName[name]
	if !exist {
		pl = new(ParsedList)
		p.parsedListByName[name] = pl
	}
	return pl
}

func (p *Processor) loadData(listName string, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	pl := p.getOrCreateParsedList(listName)
	scanner := bufio.NewScanner(file)
	lineIdx := 0
	for scanner.Scan() {
		lineIdx++
		line, _, _ := strings.Cut(scanner.Text(), "#") // Remove comments
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		typ, rule, isTypeSpecified := strings.Cut(line, ":")
		if !isTypeSpecified { // Default RuleType
			typ, rule = dlc.RuleTypeDomain, typ
		} else {
			typ = strings.ToLower(typ)
		}
		if !dlc.SupportedRuleTypes[typ] {
			return fmt.Errorf("unsupported rule type %q in %q at line %d", typ, path, lineIdx)
		}

		if typ == dlc.RuleTypeInclude {
			inc, err := parseInclusion(rule)
			if err != nil {
				return fmt.Errorf("error in %q at line %d: %w", path, lineIdx, err)
			}
			pl.Inclusions = append(pl.Inclusions, inc)
		} else {
			entry, affs, err := parseEntry(typ, rule)
			if err != nil {
				return fmt.Errorf("error in %q at line %d: %w", path, lineIdx, err)
			}
			for _, aff := range affs {
				apl := p.getOrCreateParsedList(aff)
				apl.Entries = append(apl.Entries, entry)
			}
			pl.Entries = append(pl.Entries, entry)
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("error in %q at line %d: %w", path, lineIdx+1, err)
	}
	return nil
}

func isMatchAttrFilters(entry *Entry, incFilter *Inclusion) bool {
	if len(entry.Attrs) == 0 {
		return len(incFilter.MustAttrs) == 0
	}
	for _, m := range incFilter.MustAttrs {
		if !slices.Contains(entry.Attrs, m) {
			return false
		}
	}
	for _, b := range incFilter.BanAttrs {
		if slices.Contains(entry.Attrs, b) {
			return false
		}
	}
	return true
}

// polishList trims redundant full/domain type subdomains and returns sorted lists
// A domain with attr(s) trims subdomains with same attr(s) and subdomains without attr
// A subdomain with attr(s) can only be trimmed by parent domain with same attr(s)
func polishList(roughMap map[string]*Entry) []*Entry {
	finalList := make([]*Entry, 0, len(roughMap))
	queuingList := make([]*Entry, 0, len(roughMap))
	parentsMap := make(map[string]bool)
	for _, entry := range roughMap {
		switch entry.Type { // Bypass regexp and keyword
		case dlc.RuleTypeRegexp, dlc.RuleTypeKeyword:
			finalList = append(finalList, entry)
		case dlc.RuleTypeDomain:
			parentsMap[entry.Value] = true
			if len(entry.Attrs) != 0 {
				// `sub.example.org:@attr1,@attr2`
				// Ensure no dot exists except the domain (entry.Value) part
				_, domainAndAttrs, _ := strings.Cut(entry.Plain, ":")
				parentsMap[domainAndAttrs] = true
			}
			queuingList = append(queuingList, entry)
		case dlc.RuleTypeFullDomain:
			queuingList = append(queuingList, entry)
		}
	}

	for _, qentry := range queuingList {
		isRedundant := false
		var pd string // To be parent domain (with attrs)
		if len(qentry.Attrs) == 0 {
			pd = qentry.Value
		} else {
			_, pd, _ = strings.Cut(qentry.Plain, ":")
		}
		if qentry.Type == dlc.RuleTypeFullDomain {
			pd = "." + pd // So that `domain:example.org` overrides `full:example.org`
		}
		for {
			var hasParent bool
			_, pd, hasParent = strings.Cut(pd, ".") // Go for next parent
			if !hasParent {
				break
			}
			if parentsMap[pd] {
				isRedundant = true
				break
			}
		}
		if !isRedundant {
			finalList = append(finalList, qentry)
		}
	}
	// Sort final entries
	slices.SortFunc(finalList, func(a, b *Entry) int {
		return strings.Compare(a.Plain, b.Plain)
	})
	return finalList
}

// resolveList resolves the inclusions of the named list and returns it.
func (p *Processor) resolveList(plname string) (*ParsedList, error) {
	pl, ok := p.parsedListByName[plname]
	if !ok {
		return nil, fmt.Errorf("list %q not found", plname)
	}
	if pl.Resolved {
		return pl, nil
	}
	if pl.Resolving {
		return nil, fmt.Errorf("circular inclusion in: %q", plname)
	}
	pl.Resolving = true
	defer func() { pl.Resolving = false }()

	roughEntries := make(map[string]*Entry) // Avoid basic duplicates
	for _, dentry := range pl.Entries {     // Add direct entries
		roughEntries[dentry.Plain] = dentry
	}
	for _, inc := range pl.Inclusions { // Add included entries
		ipl, err := p.resolveList(inc.Source)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve inclusion %q: %w", inc.Source, err)
		}
		isFullInc := len(inc.MustAttrs) == 0 && len(inc.BanAttrs) == 0
		// Filter the unpolished entries of the source list, otherwise selective
		// inclusion would lose rules that have been pruned in the source list as
		// redundant subdomains of a parent rule which is filtered out here.
		for _, ientry := range ipl.RoughEntries {
			if isFullInc || isMatchAttrFilters(ientry, inc) {
				roughEntries[ientry.Plain] = ientry
			}
		}
	}
	pl.RoughEntries = roughEntries
	if len(roughEntries) == 0 {
		fmt.Printf("[Warn] ignore empty list %q\n", plname)
	} else {
		pl.FinalEntries = polishList(roughEntries)
	}
	pl.Resolved = true
	return pl, nil
}

func run() error {
	fmt.Printf("using domain lists data in %q\n", *dataPath)

	// Parse all lists in the data directory
	processor := &Processor{parsedListByName: make(map[string]*ParsedList)}
	err := filepath.WalkDir(*dataPath, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		listName := strings.ToUpper(filepath.Base(path))
		if !validateSiteName(listName) {
			return fmt.Errorf("invalid list name: %q", listName)
		}
		return processor.loadData(listName, path)
	})
	if err != nil {
		return fmt.Errorf("failed to loadData: %w", err)
	}
	// Resolve the inclusions of all lists
	for plname := range processor.parsedListByName {
		if _, err := processor.resolveList(plname); err != nil {
			return fmt.Errorf("failed to resolveList %q: %w", plname, err)
		}
	}

	// Make sure output directory exists
	if err := os.MkdirAll(*outputDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}
	// Export plaintext lists
	failedCount := 0
	for rawEpList := range strings.SplitSeq(*exportLists, ",") {
		if epList := strings.TrimSpace(rawEpList); epList != "" {
			pl, exist := processor.parsedListByName[strings.ToUpper(epList)]
			if !exist || len(pl.FinalEntries) == 0 {
				fmt.Printf("[Warn] list %q does not exist or is empty\n", epList)
				continue
			}
			if err := writePlainList(epList, pl.FinalEntries); err != nil {
				fmt.Printf("[Error] failed to write list %q: %v\n", epList, err)
				failedCount++
				continue
			}
			fmt.Printf("list %q has been generated successfully\n", epList)
		}
	}

	// Generate proto sites
	listsCount := len(processor.parsedListByName)
	gs := &GeoSites{
		Sites:   make([]*router.GeoSite, 0, listsCount),
		SiteIdx: make(map[string]int, listsCount),
	}
	for siteName, pl := range processor.parsedListByName {
		if len(pl.FinalEntries) == 0 { // Skip empty lists
			continue
		}
		gs.Sites = append(gs.Sites, makeProtoList(siteName, pl.FinalEntries))
	}
	// Sort proto sites so the generated file is reproducible
	slices.SortFunc(gs.Sites, func(a, b *router.GeoSite) int {
		return strings.Compare(a.CountryCode, b.CountryCode)
	})
	for i := range gs.Sites {
		gs.SiteIdx[gs.Sites[i].CountryCode] = i
	}

	// Load tasks and generate dat files
	var tasks []DatTask
	if *datProfile == "" {
		tasks = []DatTask{{Name: *outputName, Mode: ModeAll}}
	} else {
		var err error
		tasks, err = loadTasks(*datProfile)
		if err != nil {
			return fmt.Errorf("failed to loadTasks %q: %w", *datProfile, err)
		}
	}
	for _, task := range tasks {
		if err := gs.assembleDat(task); err != nil {
			fmt.Printf("[Error] failed to assembleDat %q: %v\n", task.Name, err)
			failedCount++
		}
	}
	if failedCount > 0 {
		return fmt.Errorf("%d output file(s) failed to be generated", failedCount)
	}
	return nil
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Printf("[Fatal] critical error: %v\n", err)
		os.Exit(1)
	}
}
