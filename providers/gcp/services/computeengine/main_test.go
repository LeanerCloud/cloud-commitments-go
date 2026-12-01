package computeengine

import (
	"os"
	"testing"
	"time"

	"github.com/LeanerCloud/cloud-commitments-go/providers/gcp/internal/billingguard"
)

func TestMain(m *testing.M) {
	purchaseRetry.BaseDelay, purchaseRetry.MaxDelay = time.Millisecond, 2*time.Millisecond
	os.Exit(billingguard.Run(m))
}
