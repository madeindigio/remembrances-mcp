package kbmeta

import (
	"reflect"
	"testing"
)

func TestExtractLinks(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []Link
	}{
		{name: "none", body: "plain text", want: nil},
		{
			name: "all forms",
			body: "[[Target]] [[t2|Label]] [[t3#Head]] [[t4#Head Two|Lbl]]",
			want: []Link{
				{TargetRaw: "Target", TargetSlug: "target", Position: 0},
				{TargetRaw: "t2", TargetSlug: "t2", Label: "Label", Position: 1},
				{TargetRaw: "t3", TargetSlug: "t3", Heading: "Head", Position: 2},
				{TargetRaw: "t4", TargetSlug: "t4", Heading: "Head Two", Label: "Lbl", Position: 3},
			},
		},
		{
			name: "trimmed parts and slug normalisation",
			body: "[[ Notes/My Note.md # Sec | the label ]]",
			want: []Link{{TargetRaw: "Notes/My Note.md", TargetSlug: "notes/my-note", Heading: "Sec", Label: "the label"}},
		},
		{
			name: "dedupe by slug and heading, first wins",
			body: "[[A]] [[a|other]] [[A#h]] [[a.md]] [[B]] [[a#h|x]]",
			want: []Link{
				{TargetRaw: "A", TargetSlug: "a", Position: 0},
				{TargetRaw: "A", TargetSlug: "a", Heading: "h", Position: 1},
				{TargetRaw: "B", TargetSlug: "b", Position: 2},
			},
		},
		{name: "heading only ignored", body: "[[#local]] [[ #x ]]", want: nil},
		{name: "empty target ignored", body: "[[ ]] [[|x]] [[---]]", want: nil},
		{name: "multi-line not a link", body: "[[a\nb]]", want: nil},
		{name: "nested brackets", body: "[[[x]]]", want: []Link{{TargetRaw: "x", TargetSlug: "x"}}},
		{
			name: "fenced code excluded",
			body: "[[in]]\n```go\n[[code]]\n```\n[[out]]\n~~~\n[[tilde]]\n~~~\n",
			want: []Link{
				{TargetRaw: "in", TargetSlug: "in", Position: 0},
				{TargetRaw: "out", TargetSlug: "out", Position: 1},
			},
		},
		{
			name: "fence closes only with same char and enough length",
			body: "````\n```\n[[a]]\n~~~~\n[[b]]\n````\n[[c]]\n",
			want: []Link{{TargetRaw: "c", TargetSlug: "c"}},
		},
		{
			name: "unclosed fence runs to the end",
			body: "[[a]]\n~~~\n[[b]]\n",
			want: []Link{{TargetRaw: "a", TargetSlug: "a"}},
		},
		{
			name: "indented fence and CRLF",
			body: "  ```\r\n[[a]]\r\n  ```\r\n[[b]]\r\n",
			want: []Link{{TargetRaw: "b", TargetSlug: "b"}},
		},
		{
			name: "backtick in info string is not a fence",
			body: "``` a`b\n[[x]]\n",
			want: []Link{{TargetRaw: "x", TargetSlug: "x"}},
		},
		{
			name: "inline code excluded",
			body: "`[[a]]` [[b]] ``x [[c]] `` [[d]] `unclosed [[e]]",
			want: []Link{
				{TargetRaw: "b", TargetSlug: "b", Position: 0},
				{TargetRaw: "d", TargetSlug: "d", Position: 1},
				{TargetRaw: "e", TargetSlug: "e", Position: 2},
			},
		},
		{
			name: "code span across lines of one paragraph",
			body: "`start\n[[a]] end` [[b]]\n\n`x\n\n[[c]]`",
			want: []Link{
				{TargetRaw: "b", TargetSlug: "b", Position: 0},
				{TargetRaw: "c", TargetSlug: "c", Position: 1},
			},
		},
		{
			name: "run lengths must match",
			body: "``[[a]]` still `` [[b]]",
			want: []Link{{TargetRaw: "b", TargetSlug: "b"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractLinks(tc.body); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ExtractLinks(%q)\n got  %+v\n want %+v", tc.body, got, tc.want)
			}
		})
	}
}
