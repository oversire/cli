package problems

import "time"

// One problem.
//
//contract:problem
type Problem struct {
	ID string `json:"id" contract:"minLength=1"`
	// vendors, poll, cloud, alerts, update, hooks, ai or machines. Open set.
	Area string `json:"area"` // vendors, poll, cloud, alerts, update, hooks, ai, backup or machines. Open set.
	// The machine of the problem.
	Host    string    `json:"host"`
	Subject string    `json:"subject"`
	Message string    `json:"message"`
	Since   time.Time `json:"since" contract:"format=date-time"`
	// The page of the web app that fixes it, for example settings/vendors.
	Route string `json:"route"`
}

// The answer of GET /v1/problems.
//
//contract:problem
type ProblemsPage struct {
	Problems []Problem `json:"problems"`
}
