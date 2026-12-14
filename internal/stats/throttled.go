package stats

import (
	"fmt"
	"strconv"
	"strings"
)

// Throttled decodes `vcgencmd get_throttled`. "Now" bits are 0–3, "since boot" bits are 16–19.
type Throttled struct {
	Raw                  string `json:"raw"`
	UnderVoltage         bool   `json:"under_voltage"`
	FreqCapped           bool   `json:"freq_capped"`
	Throttled            bool   `json:"throttled"`
	SoftTempLimit        bool   `json:"soft_temp_limit"`
	UnderVoltageOccurred bool   `json:"under_voltage_occurred"`
	FreqCappedOccurred   bool   `json:"freq_capped_occurred"`
	ThrottledOccurred    bool   `json:"throttled_occurred"`
	SoftTempOccurred     bool   `json:"soft_temp_limit_occurred"`
}

func ParseThrottled(out string) (Throttled, error) {
	_, hex, ok := strings.Cut(strings.TrimSpace(out), "throttled=")
	if !ok {
		return Throttled{}, fmt.Errorf("unexpected get_throttled output %q", out)
	}
	v, err := strconv.ParseUint(strings.TrimPrefix(hex, "0x"), 16, 32)
	if err != nil {
		return Throttled{}, fmt.Errorf("bad get_throttled value %q: %w", hex, err)
	}
	bit := func(n uint) bool { return v&(1<<n) != 0 }
	return Throttled{
		Raw: hex, UnderVoltage: bit(0), FreqCapped: bit(1), Throttled: bit(2), SoftTempLimit: bit(3),
		UnderVoltageOccurred: bit(16), FreqCappedOccurred: bit(17), ThrottledOccurred: bit(18), SoftTempOccurred: bit(19),
	}, nil
}
