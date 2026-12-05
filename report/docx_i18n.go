// Ported from AntiFox (AGPL-3.0), report/reporti18n.go and report/defaults.go
package report

// Locale-aware strings for the Go side of the .docx pipeline: severity and
// status words, structured-reproduction labels and the deterministic prose used
// when no AI narrative is available. Fixed skeleton labels (chapter titles,
// table headers) live in pybuilder/report_builder.py's LABELS. Supported
// locales: en, zh-CN, zh-TW, vi; anything else is English.

import (
	"fmt"
	"strings"
	"time"
)

// DocxLocales are the report languages, in the order of docxMsgs columns.
var DocxLocales = []string{"en", "zh-CN", "zh-TW", "vi"}

// NormLocale maps a locale to one of DocxLocales; unknown values are English.
func NormLocale(l string) string {
	switch strings.ToLower(strings.TrimSpace(l)) {
	case "zh-cn", "zh_cn", "zh", "zh-hans":
		return "zh-CN"
	case "zh-tw", "zh_tw", "zh-hant", "zh-hk":
		return "zh-TW"
	case "vi", "vi-vn":
		return "vi"
	default:
		return "en"
	}
}

func localeIndex(l string) int {
	switch NormLocale(l) {
	case "zh-CN":
		return 1
	case "zh-TW":
		return 2
	case "vi":
		return 3
	default:
		return 0
	}
}

// docxMsgs: key → {en, zh-CN, zh-TW, vi}. fmt verbs must line up across columns.
var docxMsgs = map[string][4]string{
	"sev.critical": {"Critical", "严重", "嚴重", "Nghiêm trọng"},
	"sev.high":     {"High", "高危", "高危", "Cao"},
	"sev.medium":   {"Medium", "中危", "中危", "Trung bình"},
	"sev.low":      {"Low", "低危", "低危", "Thấp"},
	"sev.info":     {"Info", "信息", "資訊", "Thông tin"},
	"sev.secure":   {"Secure", "安全", "安全", "An toàn"},

	"status.pending":        {"Pending triage", "待处理", "待處理", "Chờ phân loại"},
	"status.in_progress":    {"In progress", "处理中", "處理中", "Đang xử lý"},
	"status.confirmed":      {"Confirmed", "已确认", "已確認", "Đã xác nhận"},
	"status.resolved":       {"Resolved", "已解决", "已解決", "Đã giải quyết"},
	"status.fixed":          {"Fixed", "已修复", "已修復", "Đã khắc phục"},
	"status.risk_accepted":  {"Risk accepted", "风险已接受", "風險已接受", "Chấp nhận rủi ro"},
	"status.false_positive": {"False positive", "误报", "誤報", "Dương tính giả"},
	"status.ignored":        {"Ignored", "已忽略", "已忽略", "Bỏ qua"},
	"status.duplicate":      {"Duplicate", "重复", "重複", "Trùng lặp"},

	"fix.pending":       {"Pending remediation", "待修复", "待修復", "Chờ khắc phục"},
	"fix.fixed":         {"Fixed", "已修复", "已修復", "Đã khắc phục"},
	"fix.risk_accepted": {"Risk accepted", "风险已接受", "風險已接受", "Chấp nhận rủi ro"},
	"remark.first":      {"First identified in this assessment", "本次为首次发现", "本次為首次發現", "Phát hiện lần đầu trong đợt đánh giá này"},

	"verif.verified":       {"Verified", "已验证", "已驗證", "Đã xác minh"},
	"verif.unverified":     {"Not verified", "未验证", "未驗證", "Chưa xác minh"},
	"verif.blocked":        {"Verification blocked", "验证受阻", "驗證受阻", "Xác minh bị chặn"},
	"verif.not_assessed":   {"Not assessed", "未评估", "未評估", "Chưa đánh giá"},
	"verif.false_positive": {"False positive", "误报", "誤報", "Dương tính giả"},
	"poe.none":             {"Not declared", "未声明", "未聲明", "Chưa khai báo"},
	"poe.level":            {"Level %d of 4", "第 %d 级（共 4 级）", "第 %d 級（共 4 級）", "Mức %d trên 4"},

	"target.default":  {"Target System", "目标系统", "目標系統", "Hệ thống mục tiêu"},
	"report.word":     {"Penetration Test Report", "渗透测试报告", "滲透測試報告", "Báo cáo kiểm thử xâm nhập"},
	"client.default":  {"Client", "客户", "客戶", "Khách hàng"},
	"project.default": {"Penetration Testing Project", "渗透测试项目", "滲透測試專案", "Dự án kiểm thử xâm nhập"},
	"issuer.default":  {"Security Services Team", "安全服务团队", "安全服務團隊", "Đội ngũ dịch vụ bảo mật"},

	"repro.evidence":    {"Evidence recorded during testing:", "测试过程中记录的证据：", "測試過程中記錄的證據：", "Bằng chứng ghi nhận trong quá trình kiểm thử:"},
	"repro.steps":       {"Reproduction steps (recorded traffic, in order):", "复现步骤（按顺序的真实流量记录）：", "複現步驟（依序的真實流量紀錄）：", "Các bước tái hiện (lưu lượng đã ghi, theo thứ tự):"},
	"repro.step":        {"Step %d — %s", "步骤 %d — %s", "步驟 %d — %s", "Bước %d — %s"},
	"repro.request":     {"Request:", "请求：", "請求：", "Yêu cầu:"},
	"repro.response":    {"Response:", "响应：", "回應：", "Phản hồi:"},
	"repro.none":        {"No reproduction was recorded for this finding.", "该漏洞未记录复现过程。", "此漏洞未記錄複現過程。", "Không có quá trình tái hiện nào được ghi lại cho lỗ hổng này."},
	"repro.truncated":   {"[%d more bytes not shown]", "[其余 %d 字节未显示]", "[其餘 %d 位元組未顯示]", "[%d byte còn lại không hiển thị]"},
	"repro.binary":      {"[binary body, %d bytes]", "[二进制内容，%d 字节]", "[二進位內容，%d 位元組]", "[nội dung nhị phân, %d byte]"},
	"repro.unavailable": {"[body unavailable]", "[内容不可用]", "[內容不可用]", "[không có nội dung]"},
	"role.baseline":     {"baseline (normal behaviour)", "基线（正常行为）", "基線（正常行為）", "đối chứng (hành vi bình thường)"},
	"role.proof":        {"proof", "漏洞证明", "漏洞證明", "bằng chứng"},
	"role.verification": {"verification", "补充验证", "補充驗證", "xác minh bổ sung"},
	"role.supporting":   {"supporting evidence", "辅助证据", "輔助證據", "bằng chứng hỗ trợ"},

	"fb.background": {
		"%[1]s commissioned %[2]s to perform a penetration test of the information systems of %[3]s. Security engineers simulated real-world attacker behaviour, combining manual testing with tooling to surface security risks and to provide hardening recommendations.",
		"%[1]s委托%[2]s对 %[3]s 相关信息系统实施渗透测试服务。安全服务工程师模拟攻击者行为，采取人工与工具相结合的方式，挖掘系统安全风险并提供加固建议。",
		"%[1]s委託%[2]s對 %[3]s 相關資訊系統實施滲透測試服務。安全服務工程師模擬攻擊者行為，採取人工與工具相結合的方式，挖掘系統安全風險並提供加固建議。",
		"%[1]s đã ủy quyền cho %[2]s thực hiện kiểm thử xâm nhập các hệ thống thông tin của %[3]s. Các kỹ sư bảo mật mô phỏng hành vi của kẻ tấn công thực tế, kết hợp kiểm thử thủ công với công cụ để phát hiện rủi ro bảo mật và đưa ra khuyến nghị gia cố.",
	},
	"fb.service": {
		"A total of %d security issues were identified: %d Critical, %d High, %d Medium, %d Low, %d Info.",
		"本次测试共发现 %d 个安全问题：严重 %d 个、高危 %d 个、中危 %d 个、低危 %d 个、信息 %d 个。",
		"本次測試共發現 %d 個安全問題：嚴重 %d 個、高危 %d 個、中危 %d 個、低危 %d 個、資訊 %d 個。",
		"Tổng cộng phát hiện %d vấn đề bảo mật: %d Nghiêm trọng, %d Cao, %d Trung bình, %d Thấp, %d Thông tin.",
	},
	"fb.remediation": {
		"The issues listed in this report are pending remediation. Remediation should follow the recommendations of each finding, with retesting afterwards to confirm closure.",
		"本报告所列问题均处于待修复状态，建议按各漏洞的修复建议尽快整改，修复完成后组织复测以确认漏洞闭环。",
		"本報告所列問題均處於待修復狀態，建議按各漏洞的修復建議儘快整改，修復完成後組織複測以確認漏洞閉環。",
		"Các vấn đề nêu trong báo cáo này đang chờ khắc phục. Cần khắc phục theo khuyến nghị của từng lỗ hổng, sau đó kiểm thử lại để xác nhận đã xử lý dứt điểm.",
	},
	"fb.findings_intro": {
		"%[1]s performed penetration testing against the target systems and identified %[2]d Critical, %[3]d High, %[4]d Medium, %[5]d Low and %[6]d Info findings, as listed below:",
		"%[1]s对目标系统实施渗透测试，共发现严重 %[2]d 个、高危 %[3]d 个、中危 %[4]d 个、低危 %[5]d 个、信息 %[6]d 个问题，详见下表：",
		"%[1]s對目標系統實施滲透測試，共發現嚴重 %[2]d 個、高危 %[3]d 個、中危 %[4]d 個、低危 %[5]d 個、資訊 %[6]d 個問題，詳見下表：",
		"%[1]s đã kiểm thử xâm nhập các hệ thống mục tiêu và phát hiện %[2]d lỗ hổng Nghiêm trọng, %[3]d Cao, %[4]d Trung bình, %[5]d Thấp và %[6]d Thông tin, như liệt kê dưới đây:",
	},
	"fb.overall": {
		"A total of %d security issues were identified. The overall security rating is \"%s\".",
		"本次渗透测试共发现 %d 个安全问题，系统整体安全等级评定为「%s」。",
		"本次滲透測試共發現 %d 個安全問題，系統整體安全等級評定為「%s」。",
		"Tổng cộng phát hiện %d vấn đề bảo mật. Mức độ an toàn tổng thể được đánh giá là \"%s\".",
	},
	"fb.overall_urgent": {
		" Critical or High findings are present; immediate remediation followed by retesting is recommended.",
		"其中存在严重或高危漏洞，建议立即组织修复，并在整改完成后开展复测验证。",
		"其中存在嚴重或高危漏洞，建議立即組織修復，並在整改完成後開展複測驗證。",
		" Có lỗ hổng mức Nghiêm trọng hoặc Cao; cần khắc phục ngay và kiểm thử lại sau đó.",
	},
	"fb.overall_medium": {
		" No Critical or High findings were identified; Medium findings should be remediated on schedule.",
		"未发现严重或高危漏洞，建议按计划修复中危漏洞。",
		"未發現嚴重或高危漏洞，建議按計劃修復中危漏洞。",
		" Không phát hiện lỗ hổng Nghiêm trọng hoặc Cao; nên khắc phục các lỗ hổng Trung bình theo kế hoạch.",
	},
	"fb.overall_good": {
		" Only low-risk or informational issues were found.",
		"仅发现低风险或信息类问题。",
		"僅發現低風險或資訊類問題。",
		" Chỉ phát hiện các vấn đề rủi ro thấp hoặc mang tính thông tin.",
	},
	"method.intro": {
		"The testing workflow follows the Penetration Testing Execution Standard (PTES), so that every engagement is delivered in a standardized way. It comprises the following phases:",
		"渗透测试服务流程依托于国际公认的渗透测试执行标准 PTES（Penetration Testing Execution Standard），确保每次服务标准化地进行。流程包含以下阶段：",
		"滲透測試服務流程依循國際公認的滲透測試執行標準 PTES（Penetration Testing Execution Standard），確保每次服務標準化地進行。流程包含以下階段：",
		"Quy trình kiểm thử tuân theo Tiêu chuẩn thực hiện kiểm thử xâm nhập (PTES), bảo đảm mỗi đợt kiểm thử được thực hiện theo cách chuẩn hóa. Quy trình gồm các giai đoạn sau:",
	},
	"person.lead":      {"Lead Consultant / Security Engineer", "项目负责人 / 安全工程师", "專案負責人 / 安全工程師", "Trưởng nhóm / Kỹ sư bảo mật"},
	"person.lead_role": {"Lead Consultant", "项目负责人", "專案負責人", "Trưởng nhóm"},
	"lang.directive": {
		"Write every narrative field in professional, client-ready English. Keep the JSON keys exactly as specified.",
		"Write every narrative field in Simplified Chinese (简体中文), in a professional, client-ready tone. Keep the JSON keys in English exactly as specified.",
		"Write every narrative field in Traditional Chinese (繁體中文, Taiwan usage), in a professional, client-ready tone. Keep the JSON keys in English exactly as specified.",
		"Write every narrative field in Vietnamese (tiếng Việt), in a professional, client-ready tone. Keep the JSON keys in English exactly as specified.",
	},
}

// methodology phases (PTES), per locale.
var docxMethodology = [4][]NameDesc{
	{
		{"Pre-engagement Interactions", "Both parties agree on the scope and test items; authorization, personnel and tooling are confirmed."},
		{"Intelligence Gathering", "Open-source collection, asset mapping and structure analysis of the authorized assets, ending in the test plan."},
		{"Threat Modeling", "Analysis of business assets and processes and identification of the main attack surface and risk paths."},
		{"Vulnerability Analysis", "Correlation of tool results with manual verification and reproduction in a controlled way."},
		{"Exploitation", "Low-impact, precise verification along the best attack path to confirm each risk is real."},
		{"Post-Exploitation", "Within the authorized scope, assessment of lateral movement, privilege escalation and reachable sensitive data."},
		{"Reporting", "Consolidation of findings, evidence, CVSS scores and ratings into this deliverable report."},
		{"Remediation Support", "Support for remediation and, where required, retesting to confirm closure."},
	},
	{
		{"前期沟通", "立项准备，双方协商测试范围与具体测试项，完成授权确认及人员、工具准备。"},
		{"信息收集", "围绕授权资产开展公开信息收集、资产测绘与站点结构分析，制定渗透测试实施方案。"},
		{"威胁建模", "分析业务资产与流程，评估威胁对象与能力，识别主要攻击面与风险路径。"},
		{"漏洞分析", "结合工具扫描结果进行关联分析与人工验证，在受控环境中复现，得出分析结论。"},
		{"渗透攻击", "根据分析结果选择最佳攻击路径，进行低影响的精准验证，确认风险真实性。"},
		{"后渗透攻击", "在授权范围内评估漏洞被利用后的横向移动、权限提升与敏感数据可达性。"},
		{"提交报告", "整理漏洞详情、证据、CVSS 评分与风险定级，输出可交付的渗透测试报告。"},
		{"加固防护", "在报告基础上配合客户完成整改，并在需要时开展复测以确认漏洞闭环。"},
	},
	{
		{"前期溝通", "立項準備，雙方協商測試範圍與具體測試項目，完成授權確認及人員、工具準備。"},
		{"資訊收集", "圍繞授權資產進行公開資訊收集、資產測繪與站台結構分析，制定滲透測試實施方案。"},
		{"威脅建模", "分析業務資產與流程，評估威脅對象與能力，識別主要攻擊面與風險路徑。"},
		{"漏洞分析", "結合工具掃描結果進行關聯分析與人工驗證，於受控環境中重現，得出分析結論。"},
		{"滲透攻擊", "依據分析結果選擇最佳攻擊路徑，進行低影響的精準驗證，確認風險真實性。"},
		{"後滲透攻擊", "在授權範圍內評估漏洞遭利用後的橫向移動、權限提升與敏感資料可達性。"},
		{"提交報告", "彙整漏洞詳情、證據、CVSS 評分與風險定級，輸出可交付的滲透測試報告。"},
		{"加固防護", "在報告基礎上配合客戶完成整改，並於需要時開展複測以確認漏洞閉環。"},
	},
	{
		{"Trao đổi trước kiểm thử", "Hai bên thống nhất phạm vi và hạng mục kiểm thử; xác nhận ủy quyền, nhân sự và công cụ."},
		{"Thu thập thông tin", "Thu thập thông tin công khai, lập bản đồ tài sản và phân tích cấu trúc các tài sản được ủy quyền, từ đó lập kế hoạch kiểm thử."},
		{"Mô hình hóa mối đe dọa", "Phân tích tài sản và quy trình nghiệp vụ, xác định bề mặt tấn công và các đường rủi ro chính."},
		{"Phân tích lỗ hổng", "Đối chiếu kết quả công cụ với xác minh thủ công và tái hiện có kiểm soát."},
		{"Khai thác", "Xác minh chính xác, ít tác động theo đường tấn công tối ưu để khẳng định rủi ro là có thật."},
		{"Hậu khai thác", "Trong phạm vi được ủy quyền, đánh giá khả năng di chuyển ngang, leo thang đặc quyền và tiếp cận dữ liệu nhạy cảm."},
		{"Báo cáo", "Tổng hợp lỗ hổng, bằng chứng, điểm CVSS và mức độ vào báo cáo bàn giao này."},
		{"Hỗ trợ khắc phục", "Hỗ trợ khắc phục và kiểm thử lại khi cần để xác nhận đã xử lý dứt điểm."},
	},
}

// msg returns the localized message key, formatted with args.
func msg(locale, key string, args ...any) string {
	row, ok := docxMsgs[key]
	if !ok {
		return key
	}
	s := row[localeIndex(locale)]
	if s == "" {
		s = row[0]
	}
	if len(args) == 0 {
		return s
	}
	return fmt.Sprintf(s, args...)
}

// severityName renders a localized severity word.
func severityName(locale, sev string) string {
	return msg(locale, "sev."+canonSeverity(sev))
}

// canonSeverity maps a free-form severity to critical/high/medium/low/info.
func canonSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "crit":
		return "critical"
	case "high":
		return "high"
	case "medium", "med", "moderate":
		return "medium"
	case "low":
		return "low"
	default:
		return "info"
	}
}

// statusName localizes a finding triage status.
func statusName(locale, status string) string {
	if status == "" {
		status = "pending"
	}
	if _, ok := docxMsgs["status."+status]; ok {
		return msg(locale, "status."+status)
	}
	return status
}

// fixStatus maps a triage status onto the deliverable's remediation status.
func fixStatus(locale, status string) string {
	switch status {
	case "fixed", "resolved":
		return msg(locale, "fix.fixed")
	case "risk_accepted":
		return msg(locale, "fix.risk_accepted")
	default:
		return msg(locale, "fix.pending")
	}
}

// verificationName localizes a verification status.
func verificationName(locale, v string) string {
	if v == "" {
		v = "not_assessed"
	}
	if _, ok := docxMsgs["verif."+v]; ok {
		return msg(locale, "verif."+v)
	}
	return v
}

func poeName(locale string, level int) string {
	if level <= 0 {
		return msg(locale, "poe.none")
	}
	return msg(locale, "poe.level", level)
}

func roleName(locale, role string) string {
	if _, ok := docxMsgs["role."+role]; ok {
		return msg(locale, "role."+role)
	}
	return role
}

// localizedDate formats t for the cover.
func localizedDate(locale string, t time.Time) string {
	switch NormLocale(locale) {
	case "zh-CN", "zh-TW":
		return fmt.Sprintf("%d年%d月%d日", t.Year(), int(t.Month()), t.Day())
	case "vi":
		return fmt.Sprintf("Ngày %d tháng %d năm %d", t.Day(), int(t.Month()), t.Year())
	default:
		return t.Format("January 2, 2006")
	}
}

// defaultReportTitle is "<project> <report word>" (just the word without a project).
func defaultReportTitle(locale, project string) string {
	project = strings.TrimSpace(project)
	if project == "" {
		return msg(locale, "report.word")
	}
	return project + " " + msg(locale, "report.word")
}

// pair renders "a (b)" with locale-aware parentheses; just a when b is empty.
func pair(locale, a, b string) string {
	if strings.TrimSpace(b) == "" || a == b {
		return a
	}
	if strings.HasPrefix(NormLocale(locale), "zh") {
		return a + "（" + b + "）"
	}
	return a + " (" + b + ")"
}

func methodology(locale string) []NameDesc {
	return append([]NameDesc(nil), docxMethodology[localeIndex(locale)]...)
}
