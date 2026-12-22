package registration

// EffectiveOwnership is the aggregated indirect ownership of one taxpayer as
// of a requested day. Owners are natural persons reached through direct stakes
// and approved parent links; cycles stop traversal without double counting.
type EffectiveOwnership struct {
	Taxpayer string           `json:"taxpayer"`
	TIN      string           `json:"tin"`
	AsOf     string           `json:"as_of"`
	Owners   []EffectiveOwner `json:"owners"`
	Cycles   []CycleFlag      `json:"cycles"`
}

// EffectiveOwner is one natural person with the distinct ownership paths that
// reach the queried taxpayer and their aggregated effective percentage.
type EffectiveOwner struct {
	Key              string          `json:"key"`
	FullName         string          `json:"full_name"`
	Identifier       string          `json:"identifier,omitempty"`
	Qualified        bool            `json:"qualified"`
	EffectivePercent string          `json:"effective_percent"`
	Paths            []OwnershipPath `json:"paths"`
}

// OwnershipPath is one distinct chain of ownership links and its multiplied
// percentage, exact in decimal text.
type OwnershipPath struct {
	Links   []PathLink `json:"links"`
	Percent string     `json:"percent"`
}

// PathLink is one step from a holder to the next entity or person.
type PathLink struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Percent string `json:"percent"`
}

// CycleFlag records a parent link back to a company already on the current
// path; the link is not followed.
type CycleFlag struct {
	Path        []string `json:"path"`
	RepeatedTIN string   `json:"repeated_tin"`
}
