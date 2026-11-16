package ignore

import "testing"

func TestLaterPatternWins(t *testing.T) {
	set := Empty().WithFile("", "*.log\n!keep.log\nkeep.log\n")
	if !set.Match("keep.log", false) {
		t.Fatal("later keep.log pattern must ignore the file")
	}
	if !set.Match("other.log", false) {
		t.Fatal("*.log must ignore other.log")
	}
}

func TestUnanchoredNameMatchesAnyDirectory(t *testing.T) {
	set := Empty().WithFile("", "*.log\n")
	if !set.Match("top.log", false) || !set.Match("sub/dir/top.log", false) {
		t.Fatal("a pattern with no slash matches a name at any depth")
	}
	if set.Match("top.txt", false) {
		t.Fatal("txt must not match *.log")
	}
}

func TestSlashPatternIsRelativeToIgnoreFile(t *testing.T) {
	set := Empty().WithFile("", "dir/only.txt\n")
	if !set.Match("dir/only.txt", false) {
		t.Fatal("dir/only.txt must be ignored")
	}
	if set.Match("other/only.txt", false) || set.Match("only.txt", false) {
		t.Fatal("a slash pattern must not match another directory")
	}
}

func TestTrailingSlashMatchesDirectoriesOnly(t *testing.T) {
	set := Empty().WithFile("", "secret/\n")
	if !set.Match("secret", true) {
		t.Fatal("secret/ must ignore the directory")
	}
	if set.Match("secret", false) {
		t.Fatal("secret/ must not ignore a file named secret")
	}
}

func TestChildRulesOverrideParent(t *testing.T) {
	parent := Empty().WithFile("", "*.log\n")
	child := parent.WithFile("sub", "!keep.log\n*.tmp\n")
	if child.Match("sub/keep.log", false) {
		t.Fatal("child negation must un-ignore sub/keep.log")
	}
	if !child.Match("sub/other.log", false) {
		t.Fatal("parent *.log still ignores sub/other.log")
	}
	if !child.Match("top.log", false) {
		t.Fatal("child rules must not un-ignore the parent directory")
	}
	if !child.Match("sub/a.tmp", false) {
		t.Fatal("child *.tmp must ignore sub/a.tmp")
	}
	if child.Match("other/a.tmp", false) {
		t.Fatal("child *.tmp must not apply outside sub")
	}
}

func TestCommentsAndBlankLines(t *testing.T) {
	set := Empty().WithFile("", "\n# comment\n  # indented\n*.log\n")
	if set.Match("#", false) || set.Match("comment", false) {
		t.Fatal("comments must not become patterns")
	}
	if !set.Match("a.log", false) {
		t.Fatal("*.log must still apply")
	}
}

func TestInvalidUTF8PatternIsSkipped(t *testing.T) {
	body := string([]byte{0xff, '\n'}) + "*.log\n"
	set := Empty().WithFile("", body)
	if !set.Match("a.log", false) {
		t.Fatal("a later valid pattern must still apply")
	}
}

func TestDoubleStarCrossesSegments(t *testing.T) {
	set := Empty().WithFile("", "foo/**/*.log\n")
	if !set.Match("foo/a.log", false) || !set.Match("foo/bar/a.log", false) {
		t.Fatal("** must match across directories under foo")
	}
	if set.Match("bar/a.log", false) || set.Match("foo/a.txt", false) {
		t.Fatal("** pattern must stay under foo and *.log")
	}
}
