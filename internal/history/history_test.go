package history

import "testing"

func TestInitialStrategy(t *testing.T) {
	cases := []struct {
		query string
		tok   bool
		want  SearchStrategy
	}{
		{"\u5403\u996d", true, FTSMatch},
		{" \u5403\u996d ", true, FTSMatch},
		{"\u5403\u996d", false, ContentLike},
		{"\u5f00\u4f1a meeting", true, ContentLike},
		{"message", true, ContentLike},
		{"", true, ContentLike},
		{"\U00020000", true, FTSMatch}, // extension B
		{"\u30a2", true, ContentLike},
	}
	for _, c := range cases {
		if got := InitialStrategy(c.query, c.tok); got != c.want {
			t.Errorf("InitialStrategy(%q, %v) = %v", c.query, c.tok, got)
		}
	}
	if next, ok := FTSMatch.fallback(); !ok || next != ContentLike {
		t.Error("FTSMatch falls back to ContentLike")
	}
	if _, ok := ContentLike.fallback(); ok {
		t.Error("ContentLike has no fallback")
	}
}

func TestIdeographPhrase(t *testing.T) {
	if got := ideographPhrase("\u5403\u996d"); got != "\"\u5403 \u996d\"" {
		t.Errorf("got %s", got)
	}
}
