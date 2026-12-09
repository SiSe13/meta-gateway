package adapters

import (
	"fmt"
	"testing"
)

func TestAddModelPageEnforcesAggregateLimits(t *testing.T) {
	t.Run("total response bytes", func(t *testing.T) {
		models := map[string]struct{}{}
		total, ok := addModelPage(models, []string{"first"}, maxModelTotalBytes-1, 2)
		if ok || total != maxModelTotalBytes-1 {
			t.Fatalf("addModelPage() = (%d, %v), want aggregate limit rejection", total, ok)
		}
	})

	t.Run("unique model count", func(t *testing.T) {
		models := make(map[string]struct{}, maxModelCount)
		for index := 0; index < maxModelCount; index++ {
			models[fmt.Sprintf("model-%d", index)] = struct{}{}
		}
		if _, ok := addModelPage(models, []string{"overflow"}, 0, 1); ok {
			t.Fatal("addModelPage() accepted a model beyond the aggregate count limit")
		}
	})
}
