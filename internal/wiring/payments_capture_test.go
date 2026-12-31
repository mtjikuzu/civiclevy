package wiring

import (
	"testing"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestPaymentRoutesWiring(t *testing.T) {
	t.Parallel()
	_, pack := wiringPack(t)
	c, _ := wiringPack(t)
	if routes := paymentRoutes(nil, pack, c, nil, nil); routes != nil {
		t.Fatalf("nil store routes = %v", routes)
	}
	if routes := paymentRoutes(new(store.Store), nil, c, nil, nil); routes != nil {
		t.Fatalf("nil pack routes = %v", routes)
	}
	if routes := paymentRoutes(new(store.Store), pack, nil, nil, nil); routes != nil {
		t.Fatalf("nil clock routes = %v", routes)
	}
	if routes := paymentRoutes(new(store.Store), pack, c, nil, nil); len(routes) != 10 {
		t.Fatalf("payment routes = %d, want 10", len(routes))
	}
	if paymentsmodule.ParityChecksPath != "/api/v1/payment-parity-checks/{day}" {
		t.Fatalf("parity path = %q", paymentsmodule.ParityChecksPath)
	}
	if paymentsmodule.PaymentPath != "/api/v1/payments/{payment}" {
		t.Fatalf("payment path = %q", paymentsmodule.PaymentPath)
	}
	if paymentsmodule.PaymentCancellationPath != "/api/v1/payments/{payment}/cancellation" {
		t.Fatalf("payment cancellation path = %q", paymentsmodule.PaymentCancellationPath)
	}
	if paymentsmodule.PaymentChannelsPath != "/api/v1/payment-channels" {
		t.Fatalf("payment channels path = %q", paymentsmodule.PaymentChannelsPath)
	}
	if paymentsmodule.PaymentProblemReportPath != "/api/v1/payments/{payment}/problem-reports" {
		t.Fatalf("payment problem report path = %q", paymentsmodule.PaymentProblemReportPath)
	}
	if paymentsmodule.ChequesPath != "/api/v1/cheques" ||
		paymentsmodule.ChequePath != "/api/v1/cheques/{cheque}" ||
		paymentsmodule.ChequeDishonourPath != "/api/v1/cheques/{cheque}/dishonour" {
		t.Fatalf("cheque paths = %q %q %q", paymentsmodule.ChequesPath,
			paymentsmodule.ChequePath, paymentsmodule.ChequeDishonourPath)
	}
}
