package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Liability and charge inquiry routes.
const (
	AccountLiabilitiesPath = "/api/v1/taxpayer-accounts/{account}/liabilities"
	LiabilityPath          = "/api/v1/liabilities/{liability}"
)

func (s liabilityReader) serveAccount(w http.ResponseWriter, r *http.Request) {
	s.serveResource(w, r, s.accountLiabilities, r.PathValue("account"))
}

func (s liabilityReader) serve(w http.ResponseWriter, r *http.Request) {
	s.serveResource(w, r, s.liability, r.PathValue("liability"))
}

func (s liabilityReader) serveResource(w http.ResponseWriter, r *http.Request,
	read func(context.Context, auth.Principal, string, string) (any, error), key string) {
	ctx := r.Context()
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		api.WriteProblem(w, r, api.Problem{Status: http.StatusMethodNotAllowed, Instance: api.RequestID(ctx)})
		return
	}
	actor, _ := auth.PrincipalFrom(ctx)
	result, err := read(ctx, actor, api.RequestID(ctx), key)
	if err != nil {
		api.WriteErrorProblem(w, r, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}

func (s liabilityReader) accountLiabilities(ctx context.Context, actor auth.Principal, requestID, account string) (any, error) {
	if s.store == nil {
		return nil, domain.ErrUnavailable
	}
	officer := hasAccountRole(actor, s.pack.Permissions[readAccount])
	read := AccountRead{Actor: actor, RequestID: requestID, Account: account}
	var result any
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if denial := read.checkRole(officer); denial != nil {
			denied = denial
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		visible, err := findAccounts(ctx, tx, account, "")
		if err != nil {
			return err
		}
		if len(visible) == 0 {
			denied = domain.ErrNotFound
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		read.Taxpayer, read.TaxType = visible[0].Taxpayer, visible[0].TaxType
		refusal, err := s.scope(ctx, tx, read, officer)
		if err != nil {
			return err
		}
		if refusal != nil {
			denied = refusal
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		result, err = s.list(ctx, tx, visible[0].Reference)
		return err
	})
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return nil, denied
	}
	return result, nil
}

func (s liabilityReader) liability(ctx context.Context, actor auth.Principal, requestID, reference string) (any, error) {
	if s.store == nil {
		return nil, domain.ErrUnavailable
	}
	officer := hasAccountRole(actor, s.pack.Permissions[readAccount])
	read := AccountRead{Actor: actor, RequestID: requestID}
	var result any
	var denied *domain.Error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if denial := read.checkRole(officer); denial != nil {
			denied = denial
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		header, err := findLiabilityHeader(ctx, tx, reference)
		if errors.Is(err, domain.ErrNotFound) {
			denied = domain.ErrNotFound
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		if err != nil {
			return err
		}
		read.Account, read.Taxpayer, read.TaxType = header.AccountReference, header.taxpayer, header.taxType
		refusal, err := s.scope(ctx, tx, read, officer)
		if err != nil {
			return err
		}
		if refusal != nil {
			denied = refusal
			return read.auditRead(ctx, tx, s.clock, officer, denied)
		}
		result, err = s.detail(ctx, tx, header)
		return err
	})
	if err != nil {
		return nil, err
	}
	if denied != nil {
		return nil, denied
	}
	return result, nil
}
