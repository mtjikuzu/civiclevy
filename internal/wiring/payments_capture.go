package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func paymentRoutes(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	signer *credential.Signer, taxpayers paymentsmodule.PaymentReceiptTaxpayers,
) []server.Option {
	if st == nil || pack == nil || c == nil {
		return nil
	}
	service := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: st, Pack: pack, Clock: c,
	})
	handler := paymentsmodule.NewPaymentHandler(service)
	channels := paymentsmodule.NewPaymentChannelHandler(pack, c)
	if signer == nil {
		signer, _ = credential.NewSigner(pack)
	}
	receiptSigner := PaymentReceiptSigner(signer)
	receipts := paymentsmodule.NewPaymentReceiptService(paymentsmodule.PaymentReceiptDeps{
		Store: st, Pack: pack, Clock: c, Signer: receiptSigner,
		Renderer: PaymentReceiptDocumentRenderer(signer), Taxpayers: taxpayers,
	})
	receiptHandler := paymentsmodule.NewPaymentReceiptHandler(receipts)
	cheques := paymentsmodule.NewChequeHandler(paymentsmodule.NewChequeService(
		paymentsmodule.ChequeDeps{Store: st, Pack: pack, Clock: c}))
	return []server.Option{
		server.WithRoute(paymentsmodule.PaymentPath, handler),
		server.WithRoute(paymentsmodule.ParityChecksPath, handler),
		server.WithRoute(paymentsmodule.PaymentCancellationPath, handler),
		server.WithRoute(paymentsmodule.PaymentChannelsPath, channels),
		server.WithRoute(paymentsmodule.PaymentReceiptPath, receiptHandler),
		server.WithRoute(paymentsmodule.PaymentReceiptCopiesPath, receiptHandler),
		server.WithPublicRoute(paymentsmodule.PaymentReceiptVerificationPath, receiptHandler),
		server.WithRoute(paymentsmodule.PaymentProblemReportPath, handler),
		server.WithRoute(paymentsmodule.ChequesPath, cheques),
		server.WithRoute(paymentsmodule.ChequePath, cheques),
		server.WithRoute(paymentsmodule.ChequeDishonourPath, cheques),
	}
}
