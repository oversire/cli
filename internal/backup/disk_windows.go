package backup

import (
	"path/filepath"
	"strings"
)

// sameDisk tells if a and b are on one volume.
func sameDisk(a, b string) bool {
	return strings.EqualFold(filepath.VolumeName(a), filepath.VolumeName(b))
}
