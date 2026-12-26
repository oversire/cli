package problems

import "time"

// Problem is one thing that does not work now (problem.json Problem). It closes when the state is good again.
type Problem struct {
	ID      string    `json:"id"`
	Area    string    `json:"area"` // vendors, poll, cloud, alerts, update, hooks, ai, backup or machines. Open set.
	Host    string    `json:"host"` // the machine of the problem
	Subject string    `json:"subject"`
	Message string    `json:"message"`
	Since   time.Time `json:"since"`
	Route   string    `json:"route"` // the page of the web app that fixes it, for example settings/vendors
}

// ProblemsPage is the answer of GET /v1/problems.
type ProblemsPage struct {
	Problems []Problem `json:"problems"`
}
