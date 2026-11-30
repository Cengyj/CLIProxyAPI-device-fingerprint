//go:build linux && codexdeviceaudit && codexdevicecommercial && codexdeviceidle

package serviceaudit

import (
	"testing"
	"time"
)

// Quiescence and forced GC are deliberately separate from the timed comparison.
func TestCommercialHeapAfterIdle(t *testing.T) {
	a := newCommercialAudit(t)
	a.config("device", false)
	a.start()
	defer a.stop()
	a.ready()
	a.captureHeap("device", false)
	for i, shape := range []string{"small", "large"} {
		input := steadyBody(i == 1)
		a.checkSteadyInput(shape, input)
		count := 4096
		if i == 1 {
			count = 256
		}
		a.steadyCase("device", shape, input, count)
	}
	end := time.Now()
	for _, point := range []struct {
		label string
		wait  time.Duration
	}{
		{"idle-0", 0}, {"idle-5", 5 * time.Second}, {"idle-30", 30 * time.Second}, {"idle-65", 65 * time.Second},
	} {
		if delay := time.Until(end.Add(point.wait)); delay > 0 {
			time.Sleep(delay)
		}
		a.captureHeap(point.label, true)
	}
}
