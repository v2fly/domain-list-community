package dlc

const (
	RuleTypeDomain     string = "domain"
	RuleTypeFullDomain string = "full"
	RuleTypeKeyword    string = "keyword"
	RuleTypeRegexp     string = "regexp"
	RuleTypeInclude    string = "include"
)

var SupportedRuleTypes = map[string]bool{
	RuleTypeDomain:     true,
	RuleTypeFullDomain: true,
	RuleTypeKeyword:    true,
	RuleTypeRegexp:     true,
	RuleTypeInclude:    true,
}
