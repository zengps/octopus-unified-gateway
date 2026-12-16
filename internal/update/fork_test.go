package update

import (
	"testing"

	"github.com/bestruirui/octopus/internal/conf"
)

// An upstream merge that drops the guard would let one panel click replace this
// fork with a release binary. The refusal must happen before any download.
func TestUpdateCoreRefusesOnForkBuild(t *testing.T) {
	if conf.SelfUpdateBlocked == "" {
		t.Fatal("fork build must block self-update")
	}
	if err := UpdateCore(); err == nil || err.Error() != conf.SelfUpdateBlocked {
		t.Fatalf("expected the fork refusal, got %v", err)
	}
}
