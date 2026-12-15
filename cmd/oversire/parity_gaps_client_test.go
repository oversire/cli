package main

// The leave route of a paired CLI (OVERSIRE-934). The command `oversire client unpair` comes with OVERSIRE-935.
// That change deletes this file and calls coverRoute.

func init() {
	internalRoute("POST /v1/group/leave", "gap: the command oversire client unpair comes with OVERSIRE-935")
}
