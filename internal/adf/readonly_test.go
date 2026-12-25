package adf

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const mergedTable = `{"type":"doc","version":1,"content":[
{"type":"paragraph","content":[{"type":"text","text":"Results "},{"type":"text","text":"below","marks":[{"type":"strong"}]}]},
{"type":"table","content":[
{"type":"tableRow","content":[{"type":"tableHeader","attrs":{"colspan":2},"content":[{"type":"paragraph","content":[{"type":"text","text":"Merged"}]}]}]},
{"type":"tableRow","content":[
{"type":"tableCell","content":[{"type":"bulletList","content":[{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]}]},{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"two"}]}]}]}]},
{"type":"tableCell","content":[{"type":"paragraph","content":[{"type":"text","text":"ok"}]}]}]}]}]}`

// A table markdown cannot hold whole is shown as it reads, between markers that
// say it is read-only.
func TestRichTableReadsAsATable(t *testing.T) {
	src := Source(json.RawMessage(mergedTable))
	for _, want := range []string{" table read-only -->", "| Merged |", "- one", "- two", "| ok |", "<!-- /adf:1 -->"} {
		if !strings.Contains(src, want) {
			t.Errorf("the source lacks %q:\n%s", want, src)
		}
	}
	if loss := FormatLoss(mergedTable); len(loss) != 1 || loss[0] != "table" {
		t.Errorf("loss = %v, want the table named: a replace flattens it", loss)
	}
}

func TestMergedCellsKeepTheirColumns(t *testing.T) {
	cell := func(text, attrs string) string {
		return `{"type":"tableCell","attrs":{` + attrs + `},"content":[{"type":"paragraph","content":[{"type":"text","text":"` + text + `"}]}]}`
	}
	row := func(cells ...string) string {
		return `{"type":"tableRow","content":[` + strings.Join(cells, ",") + `]}`
	}
	src := Source(json.RawMessage(`{"type":"doc","version":1,"content":[{"type":"table","content":[` + strings.Join([]string{
		row(cell("wide", `"colspan":2`), cell("c", "")),
		row(cell("tall", `"rowspan":2`), cell("b1", ""), cell("c1", "")),
		row(cell("b2", ""), cell("c2", "")),
	}, ",") + `]}]}`))
	for _, want := range []string{"| wide |  | c |", "| tall | b1 | c1 |", "|  | b2 | c2 |"} {
		if !strings.Contains(src, want) {
			t.Errorf("the source lacks %q:\n%s", want, src)
		}
	}
}

func TestReadOnlyTextIsNotEdited(t *testing.T) {
	raw := json.RawMessage(mergedTable)
	src := Source(raw)

	_, _, err := FromMarkdownWith(strings.Replace(src, "Merged", "Changed", 1), raw)
	var refusal *PlaceholderError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "read-only") {
		t.Errorf("an edit inside a read-only table: err = %v, want a refusal", err)
	}

	open, end := strings.Index(src, "<!-- adf:1:"), strings.Index(src, "<!-- /adf:1 -->")
	marker := src[open : open+strings.Index(src[open:], "\n")]
	doc, _, err := FromMarkdownWith(src[:open]+marker+"\n\n"+src[end:], raw)
	if err != nil || view(t, doc) != view(t, raw) {
		t.Errorf("markers without the text: err = %v, doc = %s", err, doc)
	}

	plain, err := save(src[:open]+src[open+len(marker):end], raw)
	if err != nil || !strings.Contains(string(plain), "Merged") || strings.Contains(string(plain), "colspan") {
		t.Errorf("without its markers the text is a plain table: err = %v, doc = %s", err, plain)
	}

	doc, _, err = FromMarkdownWith(src[:open], raw)
	if err == nil && strings.Contains(string(doc), "table") {
		t.Errorf("the deleted table is still there: %s", doc)
	}
}

func TestMarkerThatStartsALine(t *testing.T) {
	raw := json.RawMessage(`{"type":"doc","version":1,"content":[{"type":"paragraph","content":[
{"type":"mention","attrs":{"id":"1","text":"@A > B"}},{"type":"text","text":" please check"},{"type":"hardBreak"},
{"type":"mention","attrs":{"id":"2","text":"@Dana"}},{"type":"text","text":" too"}]},
{"type":"paragraph","content":[{"type":"mention","attrs":{"id":"2","text":"@Dana"}}]}]}`)
	doc, _, err := FromMarkdownWith(Source(raw), raw)
	if err != nil || view(t, doc) != view(t, raw) {
		t.Errorf("err = %v\ntext %s\ngot %s", err, Source(raw), doc)
	}
}
