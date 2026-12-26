package checks

// HomeError is a refusal or a failure of the home daemon. Status is 0 when home gave no answer.
type HomeError struct {
	Status int
	Text   string
}

func (e *HomeError) Error() string { return e.Text }
