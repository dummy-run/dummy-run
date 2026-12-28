package mdtext

import (
	"regexp"
	"strings"
	"testing"
	"unicode"

	"pgregory.net/rapid"
)

// Ordinary writing has to read the same in the file as it did before, with nothing added to it.
func TestOrdinaryProseIsUnchanged(t *testing.T) {
	for _, s := range []string{
		"The customer's basket doesn't say \"paid\" until the 2nd page [see step 4] (I waited 10 s).",
		"Ada Lovelace_Byron and first_name_field are names, and so is data-test_id.",
		"Prices from £5 to £10: 3 < 5, 7 > 2, R&D, Q&A, 50% off * terms apply, a/b, #7 and C#.",
		"The `Pay now` button and `input[name=\"card_no\"]` have no label, nor does `<main>`.",
		"Go to https://shop.example/a_b/?q=1&page=2#top, then press Tab.",
		"L'été à Köln, 価格, цена, سعر, “quoted” – dashed … done!",
		"1.4.3 Contrast (Minimum) failed. -5 degrees. C:\\Users\\ada",
		"**Bold** and *italic* words a persona chose.",
	} {
		if got := Text(s); got != s {
			t.Errorf("Text changed ordinary prose:\n %s\n %s", s, got)
		}
		if got := Block(s + "\n\n" + s); got != s+"\n\n"+s {
			t.Errorf("Block changed ordinary prose:\n %s\n %s", s, got)
		}
		if got := Quote(s); got != "> "+s {
			t.Errorf("Quote changed ordinary prose:\n %s\n %s", s, got)
		}
	}
}

func TestHostileTextBecomesPlainText(t *testing.T) {
	for in, want := range map[string]string{
		"![seen](https://x.example/p.png)":     `![seen]\(https://x.example/p.png)`,
		"[Fix it](https://x.example/login)":    `[Fix it]\(https://x.example/login)`,
		"[a]: https://x.example":               `[a]\: https://x.example`,
		"<img src=x>":                          `\<img src=x>`,
		"</details><!-- x --><https://x.test>": `\</details>\<!-- x -->\<https://x.test>`,
		"one\n\n# Forged heading":              "one  # Forged heading",
		"# Forged heading":                     `\# Forged heading`,
		"> quoted":                             `\> quoted`,
		"- item":                               `\- item`,
		"1. item":                              `1\. item`,
		"---":                                  `\---`,
		"=====":                                `\=====`,
		"~~~":                                  `\~~~`,
		"```js":                                "\\`\\`\\`js",
		"a | b":                                `a \| b`,
		`\[x](y)`:                              `\\[x]\(y)`,
		`\<img>`:                               `\\\<img>`,
		"lone ` tick [x](y)":                   "lone \\` tick [x]\\(y)",
		"`[x](y)` stays code":                  "`[x](y)` stays code",
		"` | [x](y)`":                          "\\` \\| [x]\\(y)\\`",
		"&amp; as shown":                       `\&amp; as shown`,
		"ends in \\":                           `ends in \\`,
		"\x1b[2J\u202ex":                       "[2Jx",
	} {
		if got := Text(in); got != want {
			t.Errorf("Text(%q)\n got %s\nwant %s", in, got, want)
		}
	}
}

func TestBlockKeepsItsLinesAndNothingElse(t *testing.T) {
	in := "First.\r\n\r\n## Injected\n    code\nTitle\n===\na | b\n:-- | --\n\t<b>x</b>"
	want := "First.\n\n\\## Injected\ncode\nTitle\n\\===\na \\| b\n\\:-- \\| --\n\\<b>x\\</b>"
	if got := Block(in); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestQuoteKeepsItsFormattingInsideTheQuote(t *testing.T) {
	in := "## What worked\n\n- The **basket** is clear\n\t- `a[href]` too\n\n| a | b |\n|---|---|\n\n```js\"onclick\nx < 1\n```\n[x](https://x.example) <img src=y>\n[x]: https://x.example\nlone `\n\\[kept\\]"
	want := "> ## What worked\n>\n> - The **basket** is clear\n>     - `a[href]` too\n>\n> | a | b |\n> |---|---|\n>\n> ```js\n> x < 1\n> ```\n> [x]\\(https://x.example) \\<img src=y>\n> [x]\\: https://x.example\n> lone \\`\n> \\[kept\\]"
	if got := Quote(in); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := Quote(" \n "); got != ">" {
		t.Errorf("no words: %q", got)
	}
}

func TestCodeStaysInItsSpan(t *testing.T) {
	for in, want := range map[string]string{"/pay": "/pay", "a`b": "a'b", "a\nb": "a b", "a[href] > b_c*": "a[href] > b_c*", "": " ", "a|b": "a|b"} {
		if got := Code(in); got != want {
			t.Errorf("Code(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"[lang|=en]": `[lang\|=en]`, `a\|b`: `a\ \|b`, "a`b": "a'b"} {
		if got := CodeCell(in); got != want {
			t.Errorf("CodeCell(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAddressesStayReadable(t *testing.T) {
	for in, want := range map[string]string{
		"https://shop.example/a_(b)/?q=1&r=é#top":   "https://shop.example/a_(b)/?q=1&r=é#top",
		"https://shop.example/?a=[x](y)|<b>`\"\\ z": "https://shop.example/?a=%5Bx%5D(y)%7C%3Cb%3E%60%22%5C%20z",
		"javascript:alert(1)":                       "javascript:alert(1)",
		"[x](https://x.example)":                    `[x]\(https://x.example)`,
	} {
		if got := URL(in); got != want {
			t.Errorf("URL(%q)\n got %s\nwant %s", in, got, want)
		}
	}
}

var tag = regexp.MustCompile(`^<[A-Za-z/!?]`)

// live reads one line the way CommonMark reads inline text, and returns the first link, image, definition or HTML in
// it that a renderer would act on.
func live(line string, pipes bool) string {
	for i := 0; i < len(line); {
		switch rest := line[i:]; {
		case rest[0] == '\\' && len(rest) > 1 && unicode.IsPunct(rune(rest[1])) || strings.HasPrefix(rest, "\\`") || strings.HasPrefix(rest, "\\<") || strings.HasPrefix(rest, "\\|"):
			i += 2
			continue
		case rest[0] == '`':
			ticks := rest[:len(rest)-len(strings.TrimLeft(rest, "`"))]
			end := regexp.MustCompile("[^`]" + ticks + "($|[^`])").FindStringIndex(rest)
			if end == nil {
				return "an open code span: " + rest
			}
			span := rest[:end[0]+1+len(ticks)]
			if strings.Contains(span, "|") {
				return "a pipe in a code span: " + rest
			}
			i += len(span)
			continue
		case strings.HasPrefix(rest, "]("), strings.HasPrefix(rest, "]:"), tag.MatchString(rest), pipes && rest[0] == '|':
			return rest
		}
		i++
	}
	return ""
}

func TestNoTextIsLive(t *testing.T) {
	parts := []string{"[", "]", "(", ")", ":", "<", ">", "!", "`", "``", "\\", "|", "a", "b ", "https://x.example/", "&lt;", "# ", "- ", "1. ", "\n", "\r", "*", "_", "~~~", "---", "=", "/", "img", "\u2028", "\x1b"}
	rapid.Check(t, func(rt *rapid.T) {
		in := strings.Join(rapid.SliceOfN(rapid.SampledFrom(parts), 0, 14).Draw(rt, "parts"), "")
		if got := Text(in); strings.ContainsFunc(got, unicode.IsControl) || live(got, true) != "" {
			rt.Fatalf("Text(%q) = %q is live at %q", in, got, live(got, true))
		}
		for _, l := range strings.Split(Block(in), "\n") {
			if live(l, true) != "" {
				rt.Fatalf("Block(%q) is live at %q", in, live(l, true))
			}
			if regexp.MustCompile(`^(#{1,6}( |$)|>|[-+*]( |$)|\d+[.)]( |$)|[-=]+ *$|~~~|\s)`).MatchString(l) {
				rt.Fatalf("Block(%q) starts a block with %q", in, l)
			}
		}
		for _, l := range strings.Split(Quote(in), "\n") {
			if !strings.HasPrefix(l, ">") {
				rt.Fatalf("Quote(%q) has a line outside the quote: %q", in, l)
			}
			if body := strings.TrimPrefix(l, "> "); !regexp.MustCompile("^ {0,3}(`{3,}|~{3,})[A-Za-z0-9+-]*$").MatchString(body) && live(body, false) != "" {
				rt.Fatalf("Quote(%q) is live at %q", in, live(body, false))
			}
		}
	})
}
