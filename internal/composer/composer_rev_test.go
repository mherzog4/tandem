package composer

import "testing"

func TestStaleBaseRevCorruptsDelete(t *testing.T) {
	d := NewDoc()
	if _, err := d.Apply(Op{Author: "a", BaseRev: 0, Pos: 0, Ins: "ab"}); err != nil {
		t.Fatal(err)
	}
	// A client that still claims revision 0 after the insert was applied
	// has its delete transformed as if it had not seen "ab".
	if _, err := d.Apply(Op{Author: "a", BaseRev: 0, Pos: 1, Del: 1}); err != nil {
		t.Fatal(err)
	}
	if d.Text() == "a" {
		t.Fatal("stale baseRev unexpectedly produced the intended delete")
	}

	ok := NewDoc()
	if _, err := ok.Apply(Op{Author: "a", BaseRev: 0, Pos: 0, Ins: "ab"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ok.Apply(Op{Author: "a", BaseRev: 1, Pos: 1, Del: 1}); err != nil {
		t.Fatal(err)
	}
	if ok.Text() != "a" {
		t.Fatalf("acknowledged delete left %q", ok.Text())
	}
}
