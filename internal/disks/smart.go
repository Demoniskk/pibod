package disks

import (
	"context"
	"encoding/json"
	"os/exec"
	"time"
)

// Smart is the summary the UI shows. Available is false when the drive or USB bridge hides SMART.
type Smart struct {
	Available    bool        `json:"available"`
	Message      string      `json:"message,omitempty"`
	Model        string      `json:"model,omitempty"`
	Serial       string      `json:"serial,omitempty"`
	Passed       *bool       `json:"passed,omitempty"`
	TempC        *int        `json:"temp_c,omitempty"`
	PowerOnHours *int        `json:"power_on_hours,omitempty"`
	Attributes   []SmartAttr `json:"attributes,omitempty"`
}

type SmartAttr struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Value  int    `json:"value"`
	Worst  int    `json:"worst"`
	Thresh int    `json:"thresh"`
	Raw    string `json:"raw"`
	Failed bool   `json:"failed"` // value at or below threshold
}

// ParseSmart parses `smartctl -a -j` output (ATA and NVMe).
func ParseSmart(b []byte) (Smart, error) {
	var raw struct {
		ModelName    string `json:"model_name"`
		SerialNumber string `json:"serial_number"`
		SmartStatus  *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temperature *struct {
			Current int `json:"current"`
		} `json:"temperature"`
		PowerOnTime *struct {
			Hours int `json:"hours"`
		} `json:"power_on_time"`
		ATA *struct {
			Table []struct {
				ID     int    `json:"id"`
				Name   string `json:"name"`
				Value  int    `json:"value"`
				Worst  int    `json:"worst"`
				Thresh int    `json:"thresh"`
				Raw    struct {
					String string `json:"string"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
		Smartctl struct {
			Messages []struct {
				String string `json:"string"`
			} `json:"messages"`
		} `json:"smartctl"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return Smart{}, err
	}
	s := Smart{Model: raw.ModelName, Serial: raw.SerialNumber}
	if raw.SmartStatus == nil {
		s.Message = "SMART unavailable"
		if len(raw.Smartctl.Messages) > 0 {
			s.Message = raw.Smartctl.Messages[0].String
		}
		return s, nil
	}
	s.Available = true
	s.Passed = &raw.SmartStatus.Passed
	if raw.Temperature != nil {
		s.TempC = &raw.Temperature.Current
	}
	if raw.PowerOnTime != nil {
		s.PowerOnHours = &raw.PowerOnTime.Hours
	}
	if raw.ATA != nil {
		for _, a := range raw.ATA.Table {
			s.Attributes = append(s.Attributes, SmartAttr{ID: a.ID, Name: a.Name, Value: a.Value, Worst: a.Worst, Thresh: a.Thresh, Raw: a.Raw.String, Failed: a.Thresh > 0 && a.Value <= a.Thresh})
		}
	}
	return s, nil
}

// ReadSmart runs smartctl through sudo (allow-listed), retrying with -d sat for USB bridges.
func ReadSmart(ctx context.Context, name string) Smart {
	var last Smart
	for _, extra := range [][]string{nil, {"-d", "sat"}} {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		args := append([]string{"-n", "/usr/sbin/smartctl", "-a", "-j"}, extra...)
		// smartctl uses a non-zero exit bitmask even on success, so parse the output regardless.
		out, _ := exec.CommandContext(cctx, "sudo", append(args, "/dev/"+name)...).Output()
		cancel()
		s, err := ParseSmart(out)
		if err != nil {
			last = Smart{Message: "smartctl failed"}
			continue
		}
		if s.Available {
			return s
		}
		last = s
	}
	return last
}
