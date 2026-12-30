package payments

import (
	"net/http"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
)

// PaymentChannelsPath lists configured payment channels with their dates and
// state on the statutory day.
const PaymentChannelsPath = "/api/v1/payment-channels"

const paymentChannelAccessDescription = "Payments staff may read the configured payment channels with their effective and sunset days and state on the statutory day."

var paymentChannelAccess = httproute.Access{
	Roles: paymentStaffRoles, Ownership: accessNone, Office: accessNone,
	RequiresPrincipal: true, Description: paymentChannelAccessDescription,
}

// PaymentChannelView is one configured payment channel on the statutory day.
type PaymentChannelView struct {
	Code           string `json:"code"`
	Kind           string `json:"kind"`
	Provider       string `json:"provider"`
	BankAccount    string `json:"bank_account"`
	CallbackClears bool   `json:"callback_clears"`
	SettlementDays int    `json:"settlement_days,omitempty"`
	EffectiveDay   string `json:"effective_day"`
	SunsetDay      string `json:"sunset_day,omitempty"`
	Replaces       string `json:"replaces,omitempty"`
	State          string `json:"state"`
}

type paymentChannelHandler struct {
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewPaymentChannelHandler exposes the configured payment channels read.
func NewPaymentChannelHandler(pack *countrypack.Pack, c clock.Clock) http.Handler {
	if c == nil {
		c = clock.RealClock{}
	}
	h := paymentChannelHandler{pack: pack, clock: c}
	mux := httproute.NewMux()
	mux.Handle(PaymentChannelsPath, h.serve, httproute.GET(paymentChannelAccess))
	mux.HandleUnattended("/", func(w http.ResponseWriter, r *http.Request) {
		api.WriteErrorProblem(w, r, domain.ErrNotFound)
	})
	return mux
}

func (h paymentChannelHandler) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{
			Status: http.StatusMethodNotAllowed, Title: http.StatusText(http.StatusMethodNotAllowed),
			Instance: api.RequestID(r.Context()),
		})
		return
	}
	actor, ok := paymentPrincipal(w, r)
	if !ok {
		return
	}
	if !hasPaymentStaffRole(actor) {
		api.WriteErrorProblem(w, r, domain.NewForbidden(domain.ReasonRoleMissing,
			"/roles", paymentRoleRequiredDetail))
		return
	}
	if h.pack == nil {
		api.WriteErrorProblem(w, r, domain.ErrUnavailable)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	day := countrypack.StatutoryDay(h.pack, h.clock.Now())
	writePaymentJSON(w, http.StatusOK, paymentChannelViews(h.pack, day))
}

func paymentChannelViews(pack *countrypack.Pack, day string) []PaymentChannelView {
	if pack == nil {
		return nil
	}
	channels := pack.Payments.Channels
	views := make([]PaymentChannelView, 0, len(channels))
	for _, channel := range channels {
		views = append(views, PaymentChannelView{
			Code: channel.Code, Kind: channel.Kind, Provider: channel.Provider,
			BankAccount: channel.BankAccount, CallbackClears: channel.CallbackClears,
			SettlementDays: channel.SettlementDays,
			EffectiveDay:   channel.EffectiveDay, SunsetDay: channel.SunsetDay,
			Replaces: channel.Replaces, State: channel.State(day),
		})
	}
	return views
}
