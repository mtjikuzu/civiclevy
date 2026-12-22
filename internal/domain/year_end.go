package domain

// YearEndPeriod spans the day after the last old year end through
// the first new year end, inclusive. Dates are calendar days (YYYY-MM-DD).
type YearEndPeriod struct {
	Start  string `json:"start"`
	End    string `json:"end"`
	Months int    `json:"months"`
}
