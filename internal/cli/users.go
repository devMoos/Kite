package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/devmoos/kite/internal/store"
)

// kite users: the accounts that sign in to the dashboard with an email and
// a password. They are made here, on the server, or with an invitation
// (made here or by an admin in the dashboard); nobody registers on their own.
func cmdUsers(ctx context.Context, app *App, args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	// the password comes from --password-env (for scripts), or is asked for
	password := func(env string) (string, error) {
		if env != "" {
			p := os.Getenv(env)
			if p == "" {
				return "", fmt.Errorf("the environment variable %s is empty", env)
			}
			return p, nil
		}
		a, err := readSecret(fmt.Sprintf("password (%d+ characters): ", store.MinPasswordLen))
		if err != nil {
			return "", err
		}
		if isTerminal(os.Stdin) {
			b, err := readSecret("again: ")
			if err != nil {
				return "", err
			}
			if a != b {
				return "", errors.New("the two entries differ")
			}
		}
		return a, nil
	}
	account := func(email string) (*store.APIKey, error) {
		id, err := app.Store.PasswordKey(ctx, email)
		if err != nil || id == "" {
			return nil, err
		}
		keys, err := app.Store.ListAPIKeys(ctx)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if k.ID == id {
				k := k
				return &k, nil
			}
		}
		return nil, nil
	}
	switch args[0] {
	case "add", "create":
		fs := flag.NewFlagSet("users add", flag.ContinueOnError)
		role := fs.String("role", store.RoleAdmin, "admin, operator (works with sessions) or viewer (reads)")
		tenant := fs.String("tenant", "", "put the account into a tenant of config.yaml")
		env := fs.String("password-env", "", "read the password from this environment variable instead of asking")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New("usage: kite users add <email> [--role admin|operator|viewer] [--password-env NAME]")
		}
		email := store.NormalEmail(pos[0])
		if !strings.Contains(email, "@") {
			return errors.New("an account needs an email address")
		}
		if !store.ValidRole(*role) {
			return errors.New("the role is admin, operator or viewer")
		}
		if _, ok := app.Cfg.Tenants[*tenant]; *tenant != "" && !ok {
			return fmt.Errorf("no tenant %q in config.yaml", *tenant)
		}
		if k, err := account(email); err != nil {
			return err
		} else if k != nil && !k.Revoked {
			return fmt.Errorf("%s already has an account; change its password with: kite users password %s", email, email)
		}
		pw, err := password(*env)
		if err != nil {
			return err
		}
		if len(pw) < store.MinPasswordLen {
			return fmt.Errorf("the password needs at least %d characters", store.MinPasswordLen)
		}
		k, _, err := app.Store.CreateAPIKeyIn(ctx, *tenant, "user:"+email, store.PasswordOwner, *role)
		if err != nil {
			return err
		}
		if err := app.Store.SetPassword(ctx, k.ID, email, pw); err != nil {
			_, _ = app.Store.RevokeAPIKey(ctx, k.ID)
			return err
		}
		fmt.Printf("account %s (%s) can sign in to the dashboard\n", email, k.Role)
		return nil
	case "password", "passwd":
		fs := flag.NewFlagSet("users password", flag.ContinueOnError)
		env := fs.String("password-env", "", "read the password from this environment variable instead of asking")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New("usage: kite users password <email>")
		}
		k, err := account(pos[0])
		if err != nil {
			return err
		}
		if k == nil || k.Revoked {
			return errors.New("no such account")
		}
		pw, err := password(*env)
		if err != nil {
			return err
		}
		if err := app.Store.SetPassword(ctx, k.ID, pos[0], pw); err != nil {
			return err
		}
		// whoever was signed in with the old password is signed out
		if err := app.Store.DeleteSignins(ctx, k.ID, ""); err != nil {
			return err
		}
		fmt.Println("password changed; the account's sign-ins have ended")
		return nil
	case "remove", "rm", "delete":
		if len(args) != 2 {
			return errors.New("usage: kite users remove <email>")
		}
		k, err := account(args[1])
		if err != nil {
			return err
		}
		if k == nil {
			return errors.New("no such account")
		}
		if _, err := app.Store.RevokeAPIKey(ctx, k.ID); err != nil {
			return err
		}
		if err := app.Store.DeletePassword(ctx, k.ID); err != nil {
			return err
		}
		if err := app.Store.DeleteSignins(ctx, k.ID, ""); err != nil {
			return err
		}
		fmt.Printf("%s can no longer sign in\n", store.NormalEmail(args[1]))
		return nil
	case "unlock":
		if len(args) != 2 {
			return errors.New("usage: kite users unlock <email>")
		}
		k, err := account(args[1])
		if err != nil {
			return err
		}
		if k == nil {
			return errors.New("no such account")
		}
		email := store.NormalEmail(args[1])
		// the counts live in the running server, which takes the request
		// from the database at the account's next sign-in
		if err := app.Store.RequestUnlock(ctx, email); err != nil {
			return err
		}
		if _, err := app.Store.Audit(ctx, store.AuditRecord{Tool: "accounts", Kind: "account", Summary: "unlocked " + email, Decision: "allow", Reason: "kite users unlock", DecidedBy: "cli"}); err != nil {
			return err
		}
		fmt.Printf("%s can sign in again at once\n", email)
		return nil
	case "invite":
		fs := flag.NewFlagSet("users invite", flag.ContinueOnError)
		role := fs.String("role", store.RoleOperator, "admin, operator (works with sessions) or viewer (reads)")
		tenant := fs.String("tenant", "", "put the account into a tenant of config.yaml")
		hours := fs.Int("hours", 72, "how long the invitation can be used")
		base := fs.String("url", "", "the address people open your Kite at, to print the whole link")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) > 1 {
			return errors.New("usage: kite users invite [email] [--role admin|operator|viewer] [--hours N] [--url https://your-kite]")
		}
		email := ""
		if len(pos) == 1 {
			if email = store.NormalEmail(pos[0]); !strings.Contains(email, "@") {
				return errors.New("an invitation is for an email address, or for nobody in particular")
			}
			if k, err := account(email); err != nil {
				return err
			} else if k != nil && !k.Revoked {
				return fmt.Errorf("%s already has an account", email)
			}
		}
		if *role == "" || !store.ValidRole(*role) {
			return errors.New("the role is admin, operator or viewer")
		}
		if _, ok := app.Cfg.Tenants[*tenant]; *tenant != "" && !ok {
			return fmt.Errorf("no tenant %q in config.yaml", *tenant)
		}
		if *hours < 1 || *hours > 30*24 {
			return errors.New("an invitation lasts between an hour and 30 days")
		}
		in, token, err := app.Store.CreateInvite(ctx, store.Invite{Kind: store.InviteAccount, Email: email, Role: *role, Tenant: *tenant,
			CreatedBy: "the server", Expires: time.Now().Add(time.Duration(*hours) * time.Hour)})
		if err != nil {
			return err
		}
		who := email
		if who == "" {
			who = "whoever opens it"
		}
		fmt.Printf("invitation for %s as %s, good until %s, once:\n", who, in.Role, in.Expires.Format("2 Jan 15:04"))
		printLink(*base, in.Kind, token)
		return nil
	case "reset":
		fs := flag.NewFlagSet("users reset", flag.ContinueOnError)
		base := fs.String("url", "", "the address people open your Kite at, to print the whole link")
		pos, err := parseFlags(fs, args[1:])
		if err != nil {
			return err
		}
		if len(pos) != 1 {
			return errors.New("usage: kite users reset <email> [--url https://your-kite]")
		}
		k, err := account(pos[0])
		if err != nil {
			return err
		}
		if k == nil || k.Revoked {
			return errors.New("no such account")
		}
		in, token, err := app.Store.CreateInvite(ctx, store.Invite{Kind: store.InviteReset, Email: store.NormalEmail(pos[0]), KeyID: k.ID,
			CreatedBy: "the server", Expires: time.Now().Add(24 * time.Hour)})
		if err != nil {
			return err
		}
		fmt.Printf("link for %s to set a new password, good until %s, once:\n", in.Email, in.Expires.Format("2 Jan 15:04"))
		printLink(*base, in.Kind, token)
		return nil
	case "list", "ls":
		keys, err := app.Store.ListAPIKeys(ctx)
		if err != nil {
			return err
		}
		n := 0
		for _, k := range keys {
			if k.CreatedBy != store.PasswordOwner || k.Revoked {
				continue
			}
			role := k.Role
			if role == "" {
				role = store.RoleAdmin
			}
			fmt.Printf("%-36s %-9s %s\n", strings.TrimPrefix(k.Name, "user:"), role, k.Tenant)
			n++
		}
		if n == 0 {
			fmt.Println("no accounts; add one with: kite users add <email>")
		}
		return nil
	}
	return errors.New("usage: kite users add <email> | users invite [email] | users reset <email> | users list | users password <email> | users remove <email>")
}

// printLink prints a link that sets a password: whole when the address of
// the dashboard is known, else the part that goes after it.
func printLink(base, kind, token string) {
	if base = strings.TrimRight(strings.TrimSpace(base), "/"); base != "" {
		fmt.Printf("  %s/#%s=%s\n", base, kind, token)
		return
	}
	fmt.Printf("  <the address of your Kite>/#%s=%s\n", kind, token)
	fmt.Println("or paste this code on the sign-in page:")
	fmt.Printf("  %s\n", token)
}
