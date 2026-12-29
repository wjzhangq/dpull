package progress

import (
	"fmt"
	"time"

	"github.com/docker/go-units"
)

// formatDuration formats a duration as human-readable string
func formatDuration(d time.Duration) string {
	d = d.Round(time.Second)
	h := d / time.Hour
	d -= h * time.Hour
	m := d / time.Minute
	d -= m * time.Minute
	s := d / time.Second

	if h > 0 {
		return fmt.Sprintf("%dh%dm%ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func speedText(bytesPerSec float64) string {
	return units.HumanSize(bytesPerSec) + "/s"
}

func etaText(done, total int64, bytesPerSec float64) string {
	if bytesPerSec < 1 || done >= total {
		return ""
	}
	remaining := time.Duration(float64(total-done)/bytesPerSec) * time.Second
	return formatDuration(remaining)
}
