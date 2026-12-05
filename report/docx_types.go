// Ported from AntiFox (AGPL-3.0), report/content.go
package report

// JSON schema shared with pybuilder/report_builder.py. Field tags must match the
// keys the Python builder reads.

// Doc is the whole input of the python-docx builder.
type Doc struct {
	Meta             DocMeta        `json:"meta"`
	Personnel        []DocPerson    `json:"personnel"`
	MethodologyIntro string         `json:"methodology_intro"`
	Methodology      []NameDesc     `json:"methodology"`
	Summary          SummarySection `json:"summary"`
	FindingsIntro    string         `json:"findings_intro"`
	VulnList         []VulnListRow  `json:"vuln_list"`
	SystemsDetail    []SystemDetail `json:"systems_detail"`
	OverallConcl     string         `json:"overall_conclusion"`
}

// DocMeta is the cover and running-header data. LogoPath is filled by Render
// (a file it writes next to the JSON), never by callers.
type DocMeta struct {
	CompanyName string `json:"company_name"`
	ClientName  string `json:"client_name"`
	ProjectName string `json:"project_name"`
	ReportTitle string `json:"report_title"`
	Version     string `json:"version"`
	Date        string `json:"date"`
	LogoPath    string `json:"logo_path,omitempty"`
	Locale      string `json:"locale"`
	CVSSVersion string `json:"cvss_version"`
}

// DocPerson is one personnel row.
type DocPerson struct {
	Name    string `json:"name"`
	Role    string `json:"role"`
	Contact string `json:"contact"`
}

// NameDesc is one methodology phase.
type NameDesc struct {
	Name string `json:"name"`
	Desc string `json:"desc"`
}

// SummarySection is chapter 1.
type SummarySection struct {
	Background            []string    `json:"background"`
	ServiceResult         string      `json:"service_result"`
	Systems               []SysRow    `json:"systems"`
	RemediationConclusion string      `json:"remediation_conclusion"`
	RemediationItems      []RemedyRow `json:"remediation_items"`
}

// SysRow is one affected system with its counts per severity.
type SysRow struct {
	Name    string `json:"name"`
	Address string `json:"address"`
	Crit    int    `json:"crit"`
	High    int    `json:"high"`
	Med     int    `json:"med"`
	Low     int    `json:"low"`
	Rating  string `json:"rating"`
}

// RemedyRow is one row of the remediation summary.
type RemedyRow struct {
	Idx        int    `json:"idx"`
	Object     string `json:"object"`
	Conclusion string `json:"conclusion"`
	Remark     string `json:"remark"`
}

// VulnListRow is one row of the vulnerability list.
type VulnListRow struct {
	Severity string `json:"severity"`
	Name     string `json:"name"`
	Desc     string `json:"desc"`
	Status   string `json:"status"`
}

// SystemDetail groups the findings of one target.
type SystemDetail struct {
	Name  string       `json:"name"`
	Vulns []VulnDetail `json:"vulns"`
}

// Attribute is one row of a finding's attribute table. Key selects the label
// (LABELS["attr_"+key] in the builder); Value is already localized.
type Attribute struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// VulnDetail is one finding as rendered in chapter 3.
type VulnDetail struct {
	FindingID    int64             `json:"finding_id"`
	SecNo        string            `json:"sec_no"`
	Title        string            `json:"title"`
	Severity     string            `json:"severity"`
	CVSSScore    float64           `json:"cvss_score,omitempty"`
	CVSSVector   string            `json:"cvss_vector,omitempty"`
	CVSSMetrics  map[string]string `json:"cvss_metrics,omitempty"`
	Target       string            `json:"target"`
	Attributes   []Attribute       `json:"attributes"`
	Module       string            `json:"module"`
	URL          string            `json:"url"`
	Description  []string          `json:"description"`
	TestProcess  []ProcBlock       `json:"test_process"`
	RiskAnalysis []string          `json:"risk_analysis"`
	Remediation  []string          `json:"remediation"`
	FixStatus    string            `json:"fix_status"`
}

// ProcBlock is one block of the test process: text or code. (The builder also
// knows "image" blocks, but ARTEX never emits them: a path in the data must
// only ever name a file Render wrote.)
type ProcBlock struct {
	Type    string `json:"type"` // text | code
	Content string `json:"content,omitempty"`
}
