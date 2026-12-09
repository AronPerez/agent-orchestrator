package procmem

import "testing"

func TestPressureCritical(t *testing.T) {
	for _, test := range []struct {
		source string
		raw    float64
		want   bool
	}{
		{PressureSourceMemoryStatus, 2, false},
		{PressureSourceMemoryStatus, 4, true},
		{PressureSourcePSI, 20, false},
		{PressureSourcePSI, 20.5, true},
		{PressureSourceAvailablePct, 90, false},
		{PressureSourceAvailablePct, 91, true},
		{"", 100, false},
	} {
		if got := (Pressure{Raw: test.raw, Source: test.source}).Critical(); got != test.want {
			t.Errorf("%s %v: Critical = %v, want %v", test.source, test.raw, got, test.want)
		}
	}
}
