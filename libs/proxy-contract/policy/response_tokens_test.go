package policy

import "testing"

func TestResponseTokenPolicy(t *testing.T) {
	c := validPolicy()
	token := ResponseToken{
		Method: "POST",
		Path:   "/create",
		Field:  "result.jwt",
		Claims: []string{"mode"},
		Use: []TokenUse{
			{Method: "POST", Path: "/upload/*", Bearer: true},
			{Method: "PUT", Path: "/finish", Field: "items.jwt", Part: "metadata"},
		},
	}
	c.Proxy.Rules[0].ResponseTokens = []ResponseToken{token}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(c.Proxy.NormalizedRules()[0].ResponseTokens) != 1 {
		t.Fatal("lost response token policy")
	}
	for _, bad := range []TokenUse{
		{Method: "POST", Path: "/upload/*", Field: "a.b", Bearer: true},
		{Method: "GET", Path: "/other", Part: "part", Bearer: true},
		{Method: "GET", Path: "/other", Field: "a..b"},
		{Method: "GET", Path: "/other"},
		{Method: "*", Path: "/other", Bearer: true},
		{Method: "POST", Path: "/../other", Bearer: true},
		{Method: "POST", Path: "/other?key=1", Bearer: true},
	} {
		invalid := token
		invalid.Use = []TokenUse{bad}
		if invalid.Validate() == nil {
			t.Errorf("accepted invalid use: %v", bad)
		}
	}
	for _, path := range []string{"/upload/", "/upload/a/b", "/upload/..", "/upload/a%2Fb", "/upload/*"} {
		if MatchesTokenPath("/upload/*", path) {
			t.Errorf("matched invalid path: %q", path)
		}
	}
	if !MatchesTokenPath("/upload/*", "/upload/a-1") {
		t.Fatal("valid path did not match")
	}
	c.Proxy.Rules[0].MatchPathPrefixes = []string{"/create"}
	if c.Validate() == nil {
		t.Error("allowed token use outside the rule")
	}
	c.Proxy.Rules[0].MatchPathPrefixes = nil
	c.Egress.Tunnel = []TunnelRule{{Name: "api", Host: "api.github.com", Port: 443, Reason: "test"}}
	if c.Validate() == nil {
		t.Error("allowed credential interception on a tunnel")
	}
}
