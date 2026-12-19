package policy

import "testing"

// An agent that works read-only runs only commands that read. Every bypass
// the review found for the list of writers is refused, and plain reading
// still works.
func TestReadOnlyPersonaRunsOnlyReaders(t *testing.T) {
	e, _ := newEngine(t, WorkspaceWrite)
	e.NoWrites("@reviewer")
	denied := []string{
		`sh -c 'echo>a'`, `bash -c 'rm a'`, `python3 -c "open('a','w')"`, `find . -delete`, `find . -exec rm {} ;`,
		`ls | xargs rm`, `busybox rm a`, `git -C . commit -m x`, `perl -pi -e s/a/b/ f`, `sed --in-place=bak s/a/b/ f`,
		`sed -i s/a/b/ f`, `sed -ni p f`, `sed 's/a/b/w out' f`, `sed '1e id' f`, `sort -o out f`, `tar xf a.tar`, `npm install`,
		`gofmt -w .`, `go build -o x .`, `make`, `go test ./...`, `go test -run X -o bin ./...`, `git diff --output=x`,
		`echo hi > a`, `awk -i inplace '{print}' f`, `awk '{print > "x"}' f`, `awk 'BEGIN{system("rm a")}'`,
		`rg --pre ./x foo`, `./ls`, `GOFLAGS=-o=x go vet ./...`, `cat $(echo a)`, `sudo cat a`, `cp a b`,
	}
	for _, c := range denied {
		if v := e.Evaluate(Action{Kind: KindExec, Command: c}); v.Decision != Deny {
			t.Errorf("%s: %s (%s)", c, v.Decision, v.Reason)
		}
	}
	allowed := []string{
		`ls -la`, `cat go.mod`, `head -n 5 a.go`, `tail a.log`, `grep -rn foo .`, `rg foo`, `find . -name '*.go'`,
		`git status`, `git log --oneline -5`, `git diff HEAD~1`, `git show HEAD`, `git blame a.go`, `go vet ./...`,
		`go test -run TestX ./pkg/...`, `wc -l a.go`, `sort f`, `jq . a.json`, `sed -n 1,20p a.go`, `awk '{print $1}' f`,
		`grep foo a | wc -l`, `/usr/bin/grep foo a`,
	}
	for _, c := range allowed {
		if v := e.Evaluate(Action{Kind: KindExec, Command: c}); v.Decision == Deny {
			t.Errorf("%s was refused: %s", c, v.Reason)
		}
	}
}
