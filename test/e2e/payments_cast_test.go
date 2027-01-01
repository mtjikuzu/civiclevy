package e2e

import (
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	castRoleAccountingOfficer    = "accounting_officer"
	castRoleAccountingSupervisor = "accounting_supervisor"
	castRoleChiefAccountant      = "chief_accountant"
	castRoleTreasuryOfficer      = "treasury_officer"
	castRoleCommissioner         = "commissioner"

	castPaymentsOfficerToken        = "payments-officer-a"
	castPaymentsOfficer2Token       = "payments-officer-b"
	castRefundOfficerToken          = "refund-officer-a"
	castRefundOfficer2Token         = "refund-officer-b"
	castRefundOfficerOtherToken     = "refund-officer-other-office"
	castRefundApproverToken         = "refund-approver-a"
	castRefundApprover2Token        = "refund-approver-b"
	castCommissionerToken           = "commissioner-a"
	castTreasuryOfficerToken        = "treasury-officer-a"
	castCashierToken                = "cashier-a"
	castTillSupervisorToken         = "till-supervisor-a"
	castTillSupervisor2Token        = "till-supervisor-b"
	castCustomsOfficerToken         = "customs-officer-a"
	castRefundOperatorToken         = "refund-operator-a"
	castRefundOperator2Token        = "refund-operator-b"
	castLedgerMakerToken            = "accounting-a"
	castLedgerApproverToken         = "accounting-supervisor-a"
	castChiefAccountantToken        = "chief-accountant-a"
	castAccountingOfficerBToken     = "accounting-officer-b"
	mandateMakeAccountingRequest    = "make_accounting_request"
	mandateApproveAccountingRequest = "approve_accounting_request"
	mandateReadAccount              = "read_account"
	mandateClosePeriod              = "close_period"
	mandateReconcileBank            = "reconcile_bank"
	mandateRequestRefund            = "request_refund"
	mandateRequestPlan              = "request_plan"
)

type castMember struct {
	Token      string
	Role       string
	ExtraRoles []string
	Office     string
	Mandates   []string
}

type paymentsCast struct {
	Taxpayer           castMember
	Representative     castMember
	PaymentsOfficer    castMember
	PaymentsOfficer2   castMember
	RefundOfficer      castMember
	RefundOfficer2     castMember
	RefundOfficerOther castMember
	RefundApprover     castMember
	RefundApprover2    castMember
	Commissioner       castMember
	TreasuryOfficer    castMember
	TreasuryOfficer2   castMember
	Cashier            castMember
	TillSupervisor     castMember
	TillSupervisor2    castMember
	CustomsOfficer     castMember
	RefundOperator     castMember
	RefundOperator2    castMember
	LedgerMaker        castMember
	LedgerApprover     castMember
	ChiefAccountant    castMember
	AccountingOfficerB castMember
	Service            castMember
}

var cast = paymentsCast{
	Taxpayer: castMember{
		Token: testTokenApplicant1,
		Role:  string(auth.RoleApplicant),
	},
	Representative: castMember{
		Token:    testTokenApplicant2,
		Role:     string(auth.RoleApplicant),
		Mandates: []string{mandateRequestRefund, mandateRequestPlan},
	},
	PaymentsOfficer: castMember{
		Token:    castPaymentsOfficerToken,
		Role:     paymentsmodule.RolePaymentsOfficer,
		Mandates: []string{paymentsmodule.PermissionManagePayments},
	},
	PaymentsOfficer2: castMember{
		Token:    castPaymentsOfficer2Token,
		Role:     paymentsmodule.RolePaymentsOfficer,
		Mandates: []string{paymentsmodule.PermissionManagePayments},
	},
	RefundOfficer: castMember{
		Token:    castRefundOfficerToken,
		Role:     paymentsmodule.RoleRefundOfficer,
		Mandates: []string{paymentsmodule.PermissionMakeRefundDecision},
	},
	RefundOfficer2: castMember{
		Token:    castRefundOfficer2Token,
		Role:     paymentsmodule.RoleRefundOfficer,
		Mandates: []string{paymentsmodule.PermissionMakeRefundDecision},
	},
	RefundOfficerOther: castMember{
		Token:    castRefundOfficerOtherToken,
		Role:     paymentsmodule.RoleRefundOfficer,
		Office:   "B",
		Mandates: []string{paymentsmodule.PermissionMakeRefundDecision},
	},
	RefundApprover: castMember{
		Token:      castRefundApproverToken,
		Role:       paymentsmodule.RoleRefundApprover,
		ExtraRoles: []string{castRoleTreasuryOfficer, paymentsmodule.RoleRefundOfficer},
		Mandates:   []string{paymentsmodule.PermissionApproveRefund},
	},
	Commissioner: castMember{
		Token: castCommissionerToken,
		Role:  castRoleCommissioner,
	},
	RefundApprover2: castMember{
		Token:    castRefundApprover2Token,
		Role:     paymentsmodule.RoleRefundApprover,
		Mandates: []string{paymentsmodule.PermissionApproveRefund},
	},
	TreasuryOfficer: castMember{
		Token:    castTreasuryOfficerToken,
		Role:     castRoleTreasuryOfficer,
		Mandates: []string{paymentsmodule.PermissionReleasePayout, mandateReconcileBank, mandateReadAccount},
	},
	TreasuryOfficer2: castMember{
		Token:    "treasury-officer-b",
		Role:     castRoleTreasuryOfficer,
		Mandates: []string{paymentsmodule.PermissionReleasePayout},
	},
	Cashier: castMember{
		Token:    castCashierToken,
		Role:     paymentsmodule.RoleCashier,
		Mandates: []string{paymentsmodule.PermissionOperateTill},
	},
	TillSupervisor: castMember{
		Token:    castTillSupervisorToken,
		Role:     paymentsmodule.RoleTillSupervisor,
		Mandates: []string{paymentsmodule.PermissionSuperviseTill},
	},
	TillSupervisor2: castMember{
		Token:    castTillSupervisor2Token,
		Role:     paymentsmodule.RoleTillSupervisor,
		Mandates: []string{paymentsmodule.PermissionSuperviseTill},
	},
	CustomsOfficer: castMember{
		Token:    castCustomsOfficerToken,
		Role:     paymentsmodule.RoleCustomsOfficer,
		Mandates: []string{paymentsmodule.PermissionValidateExit},
	},
	RefundOperator: castMember{
		Token: castRefundOperatorToken,
		Role:  paymentsmodule.RoleRefundOperator,
	},
	RefundOperator2: castMember{
		Token: castRefundOperator2Token,
		Role:  paymentsmodule.RoleRefundOperator,
	},
	LedgerMaker: castMember{
		Token:    castLedgerMakerToken,
		Role:     castRoleAccountingOfficer,
		Mandates: []string{mandateMakeAccountingRequest, mandateReadAccount},
	},
	LedgerApprover: castMember{
		Token:    castLedgerApproverToken,
		Role:     castRoleAccountingSupervisor,
		Mandates: []string{mandateApproveAccountingRequest, mandateClosePeriod, mandateReadAccount},
	},
	ChiefAccountant: castMember{
		Token:    castChiefAccountantToken,
		Role:     castRoleChiefAccountant,
		Mandates: []string{mandateApproveAccountingRequest, mandateReadAccount},
	},
	AccountingOfficerB: castMember{
		Token:    castAccountingOfficerBToken,
		Role:     castRoleAccountingOfficer,
		Office:   "B",
		Mandates: []string{mandateReadAccount},
	},
	Service: castMember{
		Token: testTokenService,
		Role:  string(auth.RoleService),
	},
}

func paymentsCastMembers() []castMember {
	return []castMember{
		cast.Taxpayer, cast.Representative, cast.PaymentsOfficer, cast.PaymentsOfficer2, cast.RefundOfficer,
		cast.RefundOfficer2, cast.RefundOfficerOther, cast.RefundApprover, cast.RefundApprover2, cast.Commissioner,
		cast.TreasuryOfficer, cast.TreasuryOfficer2, cast.Cashier, cast.TillSupervisor, cast.TillSupervisor2,
		cast.CustomsOfficer, cast.RefundOperator, cast.RefundOperator2, cast.LedgerMaker, cast.LedgerApprover,
		cast.ChiefAccountant, cast.AccountingOfficerB, cast.Service,
	}
}

func paymentsCastPrincipals() map[string]auth.Principal {
	office := auth.Office("A")
	members := []castMember{
		cast.PaymentsOfficer, cast.PaymentsOfficer2, cast.RefundOfficer, cast.RefundOfficer2, cast.RefundOfficerOther,
		cast.RefundApprover,
		cast.RefundApprover2, cast.Commissioner, cast.TreasuryOfficer,
		cast.TreasuryOfficer2, cast.Cashier, cast.TillSupervisor, cast.TillSupervisor2, cast.CustomsOfficer,
		cast.RefundOperator, cast.RefundOperator2, cast.AccountingOfficerB,
	}
	principals := make(map[string]auth.Principal, len(members))
	for _, member := range members {
		scoped := office
		if member.Office != "" {
			scoped = auth.Office(member.Office)
		}
		roles := []auth.Role{auth.Role(member.Role)}
		for _, role := range member.ExtraRoles {
			roles = append(roles, auth.Role(role))
		}
		principals[member.Token] = auth.Principal{
			ID:      domain.PrincipalID("principal-" + member.Token),
			Roles:   roles,
			Office:  scoped,
			Offices: []auth.Office{scoped},
		}
	}
	return principals
}

func assertCastMatchesPack(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	roles := make(map[string]bool, len(pack.Roles))
	for _, role := range pack.Roles {
		roles[role.Code] = true
	}
	principals := journeyPrincipals()
	for _, member := range paymentsCastMembers() {
		if !roles[member.Role] {
			t.Errorf("cast member %s role %q is not in the pack", member.Token, member.Role)
		}
		assertCastMandates(t, pack, member)
		principal, ok := principals[member.Token]
		if !ok {
			t.Errorf("cast member %s has no synthetic principal", member.Token)
			continue
		}
		if !principal.HasRole(auth.Role(member.Role)) {
			t.Errorf("cast principal %s roles = %v, want %q", member.Token, principal.Roles, member.Role)
		}
	}
	assertLedgerOfficerMandates(t, pack)
}

func assertCastMandates(t *testing.T, pack *countrypack.Pack, member castMember) {
	t.Helper()
	for _, mandate := range member.Mandates {
		granted := slices.Contains(pack.Permissions[mandate], member.Role)
		if member.Role == string(auth.RoleApplicant) {
			granted = slices.Contains(pack.Mandates.Actions, mandate)
		}
		if !granted {
			t.Errorf("cast member %s role %q does not hold %q", member.Token, member.Role, mandate)
		}
	}
}

func assertLedgerOfficerMandates(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	if cast.LedgerMaker.Token == cast.LedgerApprover.Token ||
		cast.LedgerMaker.Role == cast.LedgerApprover.Role {
		t.Error("ledger maker and ledger approver must be different officers")
	}
	if !slices.Contains(cast.LedgerMaker.Mandates, mandateMakeAccountingRequest) {
		t.Error("ledger maker does not hold make_accounting_request")
	}
	if !slices.Contains(cast.LedgerApprover.Mandates, mandateApproveAccountingRequest) {
		t.Error("ledger approver does not hold approve_accounting_request")
	}
	paymentRoles := pack.Permissions[paymentsmodule.PermissionManagePayments]
	for _, permission := range []string{mandateMakeAccountingRequest, mandateApproveAccountingRequest} {
		for _, role := range pack.Permissions[permission] {
			if slices.Contains(paymentRoles, role) {
				t.Errorf("role %q holds both manage_payments and %s", role, permission)
			}
		}
	}
}
