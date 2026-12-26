package vendors

import "testing"

func TestRedact(t *testing.T) {
	const token = "abcdefghijklmnop"
	for _, tc := range []struct {
		in, want string
		cut      bool
		token    string
	}{
		{in: "a " + token + " b", want: "a [secret] b", token: token},
		{in: "text abcdefghij", want: "", cut: true, token: token},
		{in: "more text abcdefghij", want: "more ", cut: true, token: token},
		{in: "text abcdefghij", want: "text abcdefghij", token: token},
		{in: "ab", want: "", cut: true, token: token},
		{in: "short short", want: "short short", token: "short"},
		{in: "tok ghp_abcdefghijklmnopqrstuvwx", want: "tok [secret]"},
		{in: "github_pat_abcdefghijklmnopqrstuv_1", want: "[secret]"},
		{in: "sk-ant-abcdefghijklmnop.", want: "[secret]."},
		{in: "plane_api_0123456789abcdef", want: "[secret]"},
		{in: "xoxb-1234567890-ab", want: "[secret]"},
		{in: "Authorization: Bearer abc.def~ghi+jkl/mno==", want: "Authorization: [secret]"},
		{in: "risk-free task-list plane_api_short", want: "risk-free task-list plane_api_short"},
		{in: "a\xffb", want: "a\uFFFDb"},
	} {
		if got := clean([]byte(tc.in), tc.cut, tc.token); got != tc.want {
			t.Errorf("%q cut %v: got %q, want %q", tc.in, tc.cut, got, tc.want)
		}
	}
}
