package fleet

// The event kinds of the fleet.
const (
	KindGroupHomeChanged    = "group.home_changed"
	KindGroupHomeRecovered  = "group.home_recovered"
	KindLinkOpened          = "link.opened"
	KindDevicePaired        = "device.paired"
	KindDeviceRevoked       = "device.revoked"
	KindDeviceAccessChanged = "device.access_changed"
	KindDaemonMoved         = "daemon.moved"
	KindDaemonUpdated       = "daemon.updated"
	KindDaemonUpdateFailed  = "daemon.update_failed"
)
