package resume

import (
	"reflect"
	"testing"

	"github.com/mr-vaibh/lazarus/internal/core/model"
)

func TestClassifyBuiltins(t *testing.T) {
	c := NewClassifier(nil, nil, "safe")
	cases := map[string]string{
		// auto_restart
		"npm run dev":                        model.ClassAutoRestart,
		"pnpm dev":                           model.ClassAutoRestart,
		"yarn start":                         model.ClassAutoRestart,
		"bun run watch":                      model.ClassAutoRestart,
		"next dev -p 3001":                   model.ClassAutoRestart,
		"npx next dev":                       model.ClassAutoRestart,
		"npx vite --port 5000":               model.ClassAutoRestart,
		"vite":                               model.ClassAutoRestart,
		"nodemon server.js":                  model.ClassAutoRestart,
		"cargo watch -x run":                 model.ClassAutoRestart,
		"air":                                model.ClassAutoRestart,
		"uvicorn app:app --reload":           model.ClassAutoRestart,
		"uvicorn --reload app:app":           model.ClassAutoRestart,
		"rails s":                            model.ClassAutoRestart,
		"bin/rails server":                   model.ClassAutoRestart,
		"docker compose up":                  model.ClassAutoRestart,
		"docker-compose up -d":               model.ClassAutoRestart,
		"tail -f /var/log/system.log":        model.ClassAutoRestart,
		"tail -n 100 -F app.log":             model.ClassAutoRestart,
		"watch -n1 date":                     model.ClassAutoRestart,
		"htop":                               model.ClassAutoRestart,
		"btop":                               model.ClassAutoRestart,
		"ssh user@host":                      model.ClassAutoRestart,
		"/usr/bin/ssh -p 22 host":            model.ClassAutoRestart,
		"mosh host":                          model.ClassAutoRestart,
		"nvim main.go":                       model.ClassAutoRestart,
		"PORT=3000 NODE_ENV=dev npm run dev": model.ClassAutoRestart,
		"env PORT=3000 npm start":            model.ClassAutoRestart,
		"nohup npm run dev":                  model.ClassAutoRestart,
		"tmux attach -t main":                model.ClassAutoRestart,
		// never_auto
		"git push":                             model.ClassNeverAuto,
		"git push --force origin main":         model.ClassNeverAuto,
		"git -C repo push":                     model.ClassNeverAuto,
		"npm publish":                          model.ClassNeverAuto,
		"cargo publish --dry-run":              model.ClassNeverAuto,
		"vercel --prod":                        model.ClassNeverAuto,
		"fly deploy":                           model.ClassNeverAuto,
		"kubectl apply -f k8s/":                model.ClassNeverAuto,
		"terraform apply -auto-approve":        model.ClassNeverAuto,
		"helm upgrade x y":                     model.ClassNeverAuto,
		"rails db:migrate":                     model.ClassNeverAuto,
		"npx prisma migrate deploy":            model.ClassNeverAuto,
		"python manage.py migrate":             model.ClassNeverAuto,
		"rm -rf build":                         model.ClassNeverAuto,
		"/bin/rm x":                            model.ClassNeverAuto,
		"sudo make install":                    model.ClassNeverAuto,
		"./scripts/deploy.sh":                  model.ClassNeverAuto,
		"bash ./scripts/deploy.sh staging":     model.ClassNeverAuto,
		"go run ./cmd/migrate up":              model.ClassNeverAuto,
		"node scripts/charge-customers.js":     model.ClassNeverAuto,
		"curl -X POST https://api.example.com": model.ClassNeverAuto,
		"API_KEY=x npx stripe charges create":  model.ClassNeverAuto,
		"nice -n 10 git push":                  model.ClassNeverAuto,
		"env -u HOME git push":                 model.ClassNeverAuto,
		"time git push":                        model.ClassNeverAuto,
		"bash -c 'cd repo && git push'":        model.ClassNeverAuto,
		"sh -ec \"make && rm -rf /tmp/x\"":     model.ClassNeverAuto,
		"docker compose down":                  model.ClassNeverAuto,
		"npx -y vercel --prod":                 model.ClassNeverAuto,
		"npx --package=x -p y prisma migrate":  model.ClassNeverAuto,
		// ready (one-off)
		"make test":         model.ClassReady,
		"go test ./...":     model.ClassReady,
		"python train.py":   model.ClassReady,
		"ls -la":            model.ClassReady,
		"":                  model.ClassReady,
		"   ":               model.ClassReady,
		"bash -c 'make'":    model.ClassReady,
		"cat file | grep x": model.ClassReady,
	}
	for cmd, want := range cases {
		if got := c.Classify(cmd); got != want {
			t.Errorf("%q: got %s want %s", cmd, got, want)
		}
	}
}

func TestNeverAutoWinsInPipelinesAndLists(t *testing.T) {
	c := NewClassifier(nil, nil, "safe")
	for _, cmd := range []string{
		"npm run dev && git push",
		"npm run build; npm publish",
		"tail -f log | tee x; rm -rf y",
		"vite || sudo reboot",
		"npm run dev & git push origin",
		"(cd x && terraform apply)",
		"npm run dev\ngit push",
	} {
		if got := c.Classify(cmd); got != model.ClassNeverAuto {
			t.Errorf("%q: got %s", cmd, got)
		}
	}
}

func TestClassifyConfigAndModeAll(t *testing.T) {
	c := NewClassifier([]string{"./run-worker.sh", "make sync"}, []string{"make deploy-*", "~*nuke*"}, "safe")
	if got := c.Classify("./run-worker.sh --queue a"); got != model.ClassAutoRestart {
		t.Errorf("user auto: %s", got)
	}
	if got := c.Classify("make sync"); got != model.ClassAutoRestart {
		t.Errorf("user auto 2: %s", got)
	}
	if got := c.Classify("make deploy-prod"); got != model.ClassNeverAuto {
		t.Errorf("user never: %s", got)
	}
	if got := c.Classify("./tools/nuke-db.sh"); got != model.ClassNeverAuto {
		t.Errorf("user never ~: %s", got)
	}
	// never_auto overrides a user auto_restart entry
	c = NewClassifier([]string{"git push"}, nil, "safe")
	if got := c.Classify("git push"); got != model.ClassNeverAuto {
		t.Errorf("never must override auto: %s", got)
	}
	all := NewClassifier(nil, nil, "all")
	if got := all.Classify("python train.py"); got != model.ClassAutoRestart {
		t.Errorf("mode all: %s", got)
	}
	if got := all.Classify("git push"); got != model.ClassNeverAuto {
		t.Errorf("mode all never: %s", got)
	}
}

func TestSplitSimple(t *testing.T) {
	got := SplitSimple(`FOO=1 env -i BAR="a b" npx --yes vite 'x y' a\ b; nohup time ls | grep "q\"z"`)
	want := [][]string{{"vite", "x y", "a b"}, {"ls"}, {"grep", `q"z`}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q want %q", got, want)
	}
	if SplitSimple("") != nil || SplitSimple("A=1 B=2") != nil {
		t.Fatal("assignments only → nothing")
	}
	// unterminated quotes don't panic
	_ = SplitSimple(`echo "abc`)
	_ = SplitSimple(`echo 'abc`)
	_ = SplitSimple(`echo \`)
}

func TestKindAndIsClaude(t *testing.T) {
	cases := []struct {
		argv []string
		want string
	}{
		{nil, model.KindShell},
		{[]string{"/bin/zsh"}, model.KindShell},
		{[]string{"-zsh"}, model.KindShell},
		{[]string{"nvim", "a"}, model.KindEditor},
		{[]string{"/opt/homebrew/bin/claude", "--model", "opus"}, model.KindClaude},
		{[]string{"claude", "-p", "do it"}, model.KindHeadless},
		{[]string{"claude", "--print", "x"}, model.KindHeadless},
		{[]string{"node", "/usr/lib/node_modules/@anthropic-ai/claude-code/cli.js"}, model.KindClaude},
		{[]string{"node", "server.js"}, model.KindProgram},
		{[]string{"npm", "run", "dev"}, model.KindProgram},
	}
	for _, tc := range cases {
		if got := Kind(tc.argv); got != tc.want {
			t.Errorf("%v: got %s want %s", tc.argv, got, tc.want)
		}
	}
	if IsClaudeArgv(nil) || IsClaudeArgv([]string{"node"}) || !IsClaudeArgv([]string{"bun", "/x/claude"}) {
		t.Error("IsClaudeArgv")
	}
}

func TestSecretName(t *testing.T) {
	pats := []string{"*KEY*", "*TOKEN*", "*SECRET*"}
	for _, n := range []string{"OPENAI_API_KEY", "github_token", "AWS_SECRET_ACCESS_KEY"} {
		if !SecretName(n, pats) {
			t.Errorf("%s should be secret", n)
		}
	}
	for _, n := range []string{"PATH", "HOME", "EDITOR"} {
		if SecretName(n, pats) {
			t.Errorf("%s should not be secret", n)
		}
	}
	if SecretName("X", []string{"["}) {
		t.Error("bad pattern must not match")
	}
}
