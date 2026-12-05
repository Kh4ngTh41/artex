package projectdocs

// Document kinds. The order is the injection order of the digest: the
// documents that bound the work come first.
const (
	KindAuthorization = "authorization"
	KindScope         = "scope"
	KindScoring       = "scoring"
	KindCredentials   = "credentials"
	KindOther         = "other"
)

// Kinds lists every kind, in digest order.
var Kinds = []string{KindAuthorization, KindScope, KindScoring, KindCredentials, KindOther}

// ValidKind reports whether k is a known kind.
func ValidKind(k string) bool {
	for _, v := range Kinds {
		if v == k {
			return true
		}
	}
	return false
}

// KindRank orders kinds for the digest; unknown kinds sort last.
func KindRank(k string) int {
	for i, v := range Kinds {
		if v == k {
			return i
		}
	}
	return len(Kinds)
}
