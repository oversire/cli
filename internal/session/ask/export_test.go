package ask

import "time"

// SetUnit makes one second of timeoutSec short.
func SetUnit(k *Asker, d time.Duration) { k.unit = d }
