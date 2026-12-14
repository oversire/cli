package main

// The routes of the agents and the defined accounts (OVERSIRE-883). The commands of the family
// `oversire agent` come with OVERSIRE-885. That change deletes this file and calls coverRoutes.

func init() {
	internalRoutesFor("gap: the command oversire agent comes with OVERSIRE-885",
		"GET /v1/agents", "GET /v1/agents/{name}", "PUT /v1/agents/{name}", "DELETE /v1/agents/{name}",
		"GET /v1/agent-accounts/{id}", "PUT /v1/agent-accounts/{id}", "DELETE /v1/agent-accounts/{id}",
		"POST /v1/agent-accounts/{id}/check", "POST /v1/agents/{name}/test")
}
