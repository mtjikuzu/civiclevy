package registration

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// OpenCasesQuery asks the open-cases port for conflicting cases on one tax
// type.
type OpenCasesQuery struct {
	Taxpayer string
	TIN      string
	TaxType  string
}

// OpenCase is one open case that may conflict with a suspension.
type OpenCase struct {
	Reference string `json:"reference"`
	TaxType   string `json:"tax_type"`
	Kind      string `json:"kind"`
	State     string `json:"state"`
}

// OpenCasesPort is the read-only port that answers which other open cases
// conflict with suspending one tax type.
type OpenCasesPort interface {
	OpenCases(ctx context.Context, query OpenCasesQuery) ([]OpenCase, error)
}

// BalanceQuery asks the balances port for the outstanding balance of one tax
// type.
type BalanceQuery struct {
	Taxpayer string
	TIN      string
	TaxType  string
}

// TaxTypeBalance is the outstanding balance reported by the balances adapter.
type TaxTypeBalance struct {
	Currency          string `json:"currency,omitempty"` // Omitted by adapters that report only pack currency.
	TaxType           string `json:"tax_type"`
	Amount            string `json:"amount,omitempty"`
	Kind              string `json:"kind"`
	Unpaid            bool   `json:"unpaid,omitempty"`
	PaymentNoticeDate string `json:"payment_notice_date,omitempty"`
}

// BalancePort is the read-only port that answers a tax type's balance.
type BalancePort interface {
	Balance(ctx context.Context, query BalanceQuery) (TaxTypeBalance, error)
}

// UnpostedReturnsQuery asks the filing port for returns that are not yet
// posted/processed for one tax type.
type UnpostedReturnsQuery struct {
	Taxpayer string
	TIN      string
	TaxType  string
}

// UnpostedReturn is one return awaiting posting with the timestamp it became
// unposted.
type UnpostedReturn struct {
	Obligation string    `json:"obligation"`
	TaxType    string    `json:"tax_type"`
	UnpostedAt time.Time `json:"unposted_at"`
	Processed  bool      `json:"processed"`
}

// FilingPauseInstruction is the pause instruction queued to Filing when a
// suspension executes.
type FilingPauseInstruction struct {
	Reference     string    `json:"reference"`
	CaseReference string    `json:"case_reference"`
	Registration  string    `json:"registration"`
	Taxpayer      string    `json:"taxpayer"`
	TaxType       string    `json:"tax_type"`
	Instruction   string    `json:"instruction"`
	CreatedAt     time.Time `json:"created_at"`
}

// UnpostedReturnsPort is the separate check port for unposted returns.
type UnpostedReturnsPort interface {
	UnpostedReturns(ctx context.Context, query UnpostedReturnsQuery) ([]UnpostedReturn, error)
}

// FilingInstructionPort records Filing pause instructions for suspension
// execution.
type FilingInstructionPort interface {
	PauseTaxType(ctx context.Context, tx pgx.Tx, instruction FilingPauseInstruction) error
}

// SuspensionFilingPort combines the local Filing ports implemented by one
// adapter; callers can inject either check and instruction port separately.
type SuspensionFilingPort interface {
	UnpostedReturnsPort
	FilingInstructionPort
}

// WithOpenCasesPort replaces the local open-cases adapter.
func WithOpenCasesPort(port OpenCasesPort) Option {
	return func(s *Service) {
		if port != nil {
			s.openCases = port
		}
	}
}

// WithBalancePort replaces the local balances adapter.
func WithBalancePort(port BalancePort) Option {
	return func(s *Service) {
		if port != nil {
			s.balances = port
		}
	}
}

// WithUnpostedReturnsPort replaces the local unposted-returns check adapter.
func WithUnpostedReturnsPort(port UnpostedReturnsPort) Option {
	return func(s *Service) {
		if port != nil {
			s.unpostedReturns = port
		}
	}
}

// WithFilingInstructionPort replaces the local filing-instruction adapter.
func WithFilingInstructionPort(port FilingInstructionPort) Option {
	return func(s *Service) {
		if port != nil {
			s.filingInstructions = port
			if filing, ok := port.(DeregistrationFilingPort); ok {
				s.deregistrationFiling = filing
			}
		}
	}
}

// WithSuspensionFilingPort replaces both local suspension filing adapters.
func WithSuspensionFilingPort(port SuspensionFilingPort) Option {
	return func(s *Service) {
		if port != nil {
			s.unpostedReturns = port
			s.filingInstructions = port
			if filing, ok := port.(DeregistrationFilingPort); ok {
				s.deregistrationFiling = filing
			}
		}
	}
}

// WithDeregistrationFilingPort replaces the local deregistration filing
// instruction adapter.
func WithDeregistrationFilingPort(port DeregistrationFilingPort) Option {
	return func(s *Service) {
		if port != nil {
			s.deregistrationFiling = port
		}
	}
}

// WithHolidays supplies the holiday calendar (YYYY-MM-DD dates) used by the
// pure business-day arithmetic.
func WithHolidays(days ...string) Option {
	return func(s *Service) {
		s.holidays = make(map[string]bool, len(days))
		for _, day := range days {
			trimmed := strings.TrimSpace(day)
			if trimmed != "" {
				s.holidays[trimmed] = true
			}
		}
	}
}

// LocalOpenCasesAdapter is the in-process local adapter for the open-cases
// port. Fixtures support synthetic tests and local setup.
type LocalOpenCasesAdapter struct {
	mu    sync.RWMutex
	cases map[string][]OpenCase
}

// NewLocalOpenCasesAdapter returns an empty local open-cases adapter.
func NewLocalOpenCasesAdapter() *LocalOpenCasesAdapter {
	return &LocalOpenCasesAdapter{cases: make(map[string][]OpenCase)}
}

// SeedOpenCase adds one open-case fixture keyed by its tax type.
func (a *LocalOpenCasesAdapter) SeedOpenCase(item OpenCase) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cases == nil {
		a.cases = make(map[string][]OpenCase)
	}
	a.cases[item.TaxType] = append(a.cases[item.TaxType], item)
}

// CloseOpenCase marks the named fixture case closed so later reads skip it.
func (a *LocalOpenCasesAdapter) CloseOpenCase(taxType, reference string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := a.cases[taxType]
	for i := range entries {
		if entries[i].Reference == reference {
			entries[i].State = TypeRegistrationStateClosed
		}
	}
	a.cases[taxType] = entries
}

// OpenCases returns every open conflicting case for the queried tax type
// ordered deterministically by reference.
func (a *LocalOpenCasesAdapter) OpenCases(_ context.Context, query OpenCasesQuery) ([]OpenCase, error) {
	if strings.TrimSpace(query.TaxType) == "" {
		return nil, fmt.Errorf("open cases query requires a tax type")
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	entries := a.cases[query.TaxType]
	out := make([]OpenCase, 0, len(entries))
	for _, entry := range entries {
		if entry.State == TypeRegistrationStateClosed {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// LocalBalanceAdapter is the in-process local adapter for the balances port.
type LocalBalanceAdapter struct {
	mu       sync.RWMutex
	balances map[string]TaxTypeBalance
}

// NewLocalBalanceAdapter returns an empty local balances adapter.
func NewLocalBalanceAdapter() *LocalBalanceAdapter {
	return &LocalBalanceAdapter{balances: make(map[string]TaxTypeBalance)}
}

// SeedBalance stores the balance fixture for its tax type.
func (a *LocalBalanceAdapter) SeedBalance(balance TaxTypeBalance) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.balances == nil {
		a.balances = make(map[string]TaxTypeBalance)
	}
	a.balances[balance.TaxType] = balance
}

// ClearBalance removes the fixture for one tax type.
func (a *LocalBalanceAdapter) ClearBalance(taxType string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.balances, taxType)
}

// Balance returns the fixture balance for the queried tax type, or a zero
// balance when no fixture exists.
func (a *LocalBalanceAdapter) Balance(_ context.Context, query BalanceQuery) (TaxTypeBalance, error) {
	if strings.TrimSpace(query.TaxType) == "" {
		return TaxTypeBalance{}, fmt.Errorf("balance query requires a tax type")
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if balance, ok := a.balances[query.TaxType]; ok {
		return balance, nil
	}
	return TaxTypeBalance{TaxType: query.TaxType, Kind: BalanceKindNone}, nil
}

// LocalSuspensionFilingAdapter is the in-process local Filing adapter for
// suspension cases. It holds unposted return fixtures and records pause
// instructions both in memory and transactionally in filing_instruction.
type LocalSuspensionFilingAdapter struct {
	mu           sync.RWMutex
	returns      map[string][]UnpostedReturn
	pauses       []FilingPauseInstruction
	received     map[string]int // instruction reference to local delivery order
	finalPeriods []FilingFinalPeriodInstruction
	restores     []FilingRestoreInstruction
}

// NewLocalSuspensionFilingAdapter returns an empty local suspension filing
// adapter.
func NewLocalSuspensionFilingAdapter() *LocalSuspensionFilingAdapter {
	return &LocalSuspensionFilingAdapter{returns: make(map[string][]UnpostedReturn)}
}

func unpostedKey(taxpayer, taxType string) string {
	return taxpayer + "\x00" + taxType
}

// SeedUnpostedReturn adds one unposted return fixture.
func (a *LocalSuspensionFilingAdapter) SeedUnpostedReturn(taxpayer, taxType string, item UnpostedReturn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.returns == nil {
		a.returns = make(map[string][]UnpostedReturn)
	}
	if item.TaxType == "" {
		item.TaxType = taxType
	}
	key := unpostedKey(taxpayer, taxType)
	a.returns[key] = append(a.returns[key], item)
}

// MarkPosted marks a return obligation processed so later reads skip it.
func (a *LocalSuspensionFilingAdapter) MarkPosted(taxpayer, taxType, obligation string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	entries := a.returns[unpostedKey(taxpayer, taxType)]
	for i := range entries {
		if entries[i].Obligation == obligation {
			entries[i].Processed = true
		}
	}
	a.returns[unpostedKey(taxpayer, taxType)] = entries
}

// UnpostedReturns returns every unprocessed return for the queried taxpayer
// and tax type.
func (a *LocalSuspensionFilingAdapter) UnpostedReturns(_ context.Context, query UnpostedReturnsQuery) ([]UnpostedReturn, error) {
	if strings.TrimSpace(query.TaxType) == "" {
		return nil, fmt.Errorf("unposted returns query requires a tax type")
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	entries := a.returns[unpostedKey(query.Taxpayer, query.TaxType)]
	out := make([]UnpostedReturn, 0, len(entries))
	for _, entry := range entries {
		if entry.Processed {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// PauseTaxType records the pause instruction inside tx and remembers it for
// local inspection.
func (a *LocalSuspensionFilingAdapter) PauseTaxType(ctx context.Context, tx pgx.Tx, instruction FilingPauseInstruction) error {
	if tx == nil {
		return fmt.Errorf("record filing pause instruction: transaction unavailable")
	}
	if instruction.Reference == "" || instruction.CaseReference == "" ||
		instruction.Registration == "" || instruction.Taxpayer == "" || instruction.TaxType == "" {
		return fmt.Errorf("record filing pause instruction: missing required field")
	}
	if instruction.Instruction == "" {
		instruction.Instruction = "pause"
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO filing_instruction
		 (reference, case_ref, registration, taxpayer, tax_type, instruction, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)
		 ON CONFLICT (reference) DO NOTHING`,
		instruction.Reference, instruction.CaseReference, instruction.Registration,
		instruction.Taxpayer, instruction.TaxType, instruction.Instruction, instruction.CreatedAt.UTC(),
	); err != nil {
		return fmt.Errorf("record filing pause instruction: %w", err)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, existing := range a.pauses {
		if existing.Reference == instruction.Reference {
			return nil
		}
	}
	a.pauses = append(a.pauses, instruction)
	return nil
}

// PauseInstructions returns the recorded pause instructions in insertion
// order.
func (a *LocalSuspensionFilingAdapter) PauseInstructions() []FilingPauseInstruction {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]FilingPauseInstruction(nil), a.pauses...)
}
