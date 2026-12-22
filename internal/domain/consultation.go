package domain

// PublicValidity is the complete public projection before signing.
type PublicValidity struct {
	Valid     bool   `json:"valid"`
	Status    string `json:"status"`
	Name      string `json:"name,omitempty"`
	Effective string `json:"effective_date,omitempty"`
	Cessation string `json:"cessation_date,omitempty"`
}

// Consultation binds a public answer to the canonical number queried.
type Consultation struct {
	Number     string         `json:"number"`
	AnswerTime string         `json:"answer_time"`
	Result     PublicValidity `json:"result"`
}
