package main

func init() {
	internalRoutesFor("the daemons send their agent account rows to home", "POST /v1/agent-accounts/report")
	internalRoutesFor("home asks a member to read its agent accounts for a refresh", "POST /v1/agent-accounts/read")
}
