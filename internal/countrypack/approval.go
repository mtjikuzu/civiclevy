package countrypack

import (
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/approval"
)

// ApprovalSchedule declares one named review route in the pack.
type ApprovalSchedule struct {
	Chain []approval.Level `json:"chain,omitempty"`
	Bands []ApprovalBand   `json:"bands,omitempty"`
}

// ApprovalBand uses decimal amounts in the pack currency. Omit Until for
// an open upper end.
type ApprovalBand struct {
	From  string           `json:"from"`
	Until *string          `json:"until,omitempty"`
	Chain []approval.Level `json:"chain"`
}

const (
	approvalSetting   = "approvalSchedules"
	filingApprovalKey = "filing.approvals"
	supervisorRole    = "supervisor"
)

func (p *Pack) checkApprovalSchedules() error {
	for name := range p.ApprovalSchedules {
		if _, err := p.ApprovalReview(name); err != nil {
			return err
		}
	}
	return nil
}

// ApprovalReview returns a detached schedule and role catalogue to pin at
// submission. The owner supplies the maker, contributors and any amount.
func (p *Pack) ApprovalReview(name string) (approval.Review, error) {
	raw, ok := p.ApprovalSchedules[name]
	if !ok || strings.TrimSpace(name) == "" {
		return approval.Review{}, invalid(approvalSetting, reasonMissingCode)
	}
	return p.reviewFromSchedule(raw, approvalSetting)
}

// ApprovalRoles returns the pack's role catalogue for approval schedule
// validation.
func (p *Pack) ApprovalRoles() []string {
	return p.approvalRoles()
}

// FilingApproval returns the pinned approval chain for one Filing request
// kind. Filing approvals are non-monetary chains in the shape approval
// evaluates.
func (p *Pack) FilingApproval(kind string) (approval.Review, error) {
	raw, ok := p.Filing.Approvals[kind]
	if !ok || strings.TrimSpace(kind) == "" {
		return approval.Review{}, invalid(filingApprovalKey, reasonMissingCode)
	}
	setting := filingApprovalKey + "." + kind
	if raw.Bands != nil {
		return approval.Review{}, invalid(setting, "filing approvals use a chain, not bands")
	}
	return p.reviewFromSchedule(raw, setting)
}

func (p *Pack) reviewFromSchedule(raw ApprovalSchedule, setting string) (approval.Review, error) {
	var r approval.Review
	r.Roles = p.approvalRoles()
	r.Schedule.Chain = slices.Clone(raw.Chain)
	if raw.Bands != nil {
		r.Schedule.Bands = make([]approval.Band, len(raw.Bands))
	}
	for i, b := range raw.Bands {
		band, err := p.approvalBand(b, setting)
		if err != nil {
			return approval.Review{}, err
		}
		r.Schedule.Bands[i] = band
	}
	if err := r.Schedule.Validate(r.Roles); err != nil {
		return approval.Review{}, invalid(setting, err.Error())
	}
	return r, nil
}

func (p *Pack) approvalBand(b ApprovalBand, setting string) (approval.Band, error) {
	from, err := p.Money(b.From)
	if err != nil {
		return approval.Band{}, invalid(setting, reasonInvalidThreshold)
	}
	band := approval.Band{From: from, Chain: slices.Clone(b.Chain)}
	if b.Until != nil {
		until, err := p.Money(*b.Until)
		if err != nil {
			return approval.Band{}, invalid(setting, reasonInvalidThreshold)
		}
		band.Until = &until
	}
	return band, nil
}

func (p *Pack) approvalRoles() []string {
	roles := make([]string, len(p.Roles))
	for i, role := range p.Roles {
		roles[i] = role.Code
	}
	return roles
}

const paymentsApprovals = "payments.approvals"

func (p *Pack) checkPaymentsApprovals() error {
	for kind := range p.Payments.Approvals {
		if _, err := p.PaymentsApproval(kind); err != nil {
			return err
		}
	}
	return nil
}

// PaymentsApproval validates a payments target kind's entire schedule against
// the pack's declared roles, including levels in other bands.
func (p *Pack) PaymentsApproval(kind string) (approval.Review, error) {
	raw, ok := p.Payments.Approvals[kind]
	if !ok || strings.TrimSpace(kind) == "" {
		return approval.Review{}, invalid(paymentsApprovals, reasonMissingCode)
	}
	return p.reviewFromSchedule(raw, paymentsApprovals+"."+kind)
}

const accountingApprovals = "accounting.approvals"

func (p *Pack) checkAccountingApprovals() error {
	if len(p.Accounting.Approvals) == 0 {
		return invalid(accountingApprovals, reasonMissingCode)
	}
	for kind := range p.Accounting.Approvals {
		if _, err := p.AccountingApproval(kind); err != nil {
			return err
		}
	}
	return nil
}

// AccountingApproval validates a kind's entire schedule against the roles
// allowed to decide accounting requests, including levels in other bands.
func (p *Pack) AccountingApproval(kind string) (approval.Review, error) {
	raw, ok := p.Accounting.Approvals[kind]
	if !ok || strings.TrimSpace(kind) == "" {
		return approval.Review{}, invalid(accountingApprovals, reasonMissingCode)
	}
	setting := accountingApprovals + "." + kind
	r, err := p.reviewFromSchedule(raw, setting)
	if err != nil {
		return approval.Review{}, err
	}
	if err := r.Schedule.Validate(p.Permissions["approve_accounting_request"]); err != nil {
		return approval.Review{}, invalid(setting, err.Error())
	}
	return r, nil
}
