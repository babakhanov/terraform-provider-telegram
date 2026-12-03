// telegram-auth signs a Telegram account in once, interactively, and saves the
// MTProto session terraform-provider-telegram then uses non-interactively.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
	"golang.org/x/term"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

var version = "dev"

const usage = `telegram-auth — sign in for terraform-provider-telegram

Usage:
  telegram-auth login   [flags]   sign in (phone, login code, 2FA password) and save the session
  telegram-auth status  [flags]   show which account the saved session belongs to
  telegram-auth export  [flags]   print the session as one base64 line, for a CI secret (TELEGRAM_SESSION)
  telegram-auth logout  [flags]   end the session at Telegram and delete the session file
  telegram-auth version

Flags:
  -api-id        Telegram API id        (default: $TELEGRAM_API_ID, else asked)
  -api-hash      Telegram API hash      (default: $TELEGRAM_API_HASH, else asked; prefer the environment — flags show in ps)
  -session-file  where the session lives (default: $TELEGRAM_SESSION_FILE, else %s)
  -phone         phone number, international format (login only; default: $TELEGRAM_PHONE, else asked)

api_id and api_hash are created once per account at https://my.telegram.org → API development tools.
The session file gives full access to the account: it is written with mode 0600; never commit it.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, usage, tgclient.DefaultSessionFile())
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	fs.Usage = func() { fmt.Fprintf(os.Stderr, usage, tgclient.DefaultSessionFile()) }
	apiID := fs.String("api-id", os.Getenv("TELEGRAM_API_ID"), "")
	apiHash := fs.String("api-hash", os.Getenv("TELEGRAM_API_HASH"), "")
	file := fs.String("session-file", os.Getenv("TELEGRAM_SESSION_FILE"), "")
	phone := fs.String("phone", os.Getenv("TELEGRAM_PHONE"), "")
	_ = fs.Parse(os.Args[2:])
	if *file == "" {
		*file = tgclient.DefaultSessionFile()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var err error
	switch cmd {
	case "login":
		err = login(ctx, *apiID, *apiHash, *file, *phone)
	case "status":
		err = status(ctx, *apiID, *apiHash, *file)
	case "export":
		err = export(*file)
	case "logout":
		err = logout(ctx, *apiID, *apiHash, *file)
	case "version", "-v", "--version":
		fmt.Println(version)
	case "help", "-h", "--help":
		fs.Usage()
	default:
		fs.Usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "telegram-auth:", err)
		os.Exit(1)
	}
}

var stdin = bufio.NewReader(os.Stdin)

func ask(prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	line, err := stdin.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// askSecret reads without echo when the terminal allows it.
func askSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return ask(prompt)
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return strings.TrimSpace(string(b)), err
}

func credentials(id, hash string, interactive bool) (int, string, error) {
	var err error
	if id == "" && interactive {
		if id, err = ask("API id (https://my.telegram.org → API development tools): "); err != nil {
			return 0, "", err
		}
	}
	if hash == "" && interactive {
		if hash, err = askSecret("API hash: "); err != nil {
			return 0, "", err
		}
	}
	n, convErr := strconv.Atoi(strings.TrimSpace(id))
	if convErr != nil || n <= 0 || hash == "" {
		return 0, "", errors.New("TELEGRAM_API_ID (a number) and TELEGRAM_API_HASH are required")
	}
	return n, hash, nil
}

func client(id int, hash, file string) *telegram.Client {
	return telegram.NewClient(id, hash, telegram.Options{
		SessionStorage: &session.FileStorage{Path: file},
		NoUpdates:      true,
	})
}

func describe(u *tg.User) string {
	name := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if u.Username != "" {
		name += " (@" + u.Username + ")"
	}
	return fmt.Sprintf("%s, id %d", name, u.ID)
}

// prompter answers gotd's sign-in flow from the terminal.
type prompter struct{ phone string }

func (p prompter) Phone(context.Context) (string, error) {
	if p.phone != "" {
		return p.phone, nil
	}
	return ask("Phone number (international format, e.g. +491701234567): ")
}

func (prompter) Code(_ context.Context, sent *tg.AuthSentCode) (string, error) {
	where := "Telegram sent a login code"
	switch sent.Type.(type) {
	case *tg.AuthSentCodeTypeApp:
		where = "Telegram sent a login code to your other Telegram apps (the chat named “Telegram”)"
	case *tg.AuthSentCodeTypeSMS:
		where = "Telegram sent a login code by SMS"
	case *tg.AuthSentCodeTypeCall, *tg.AuthSentCodeTypeFlashCall, *tg.AuthSentCodeTypeMissedCall:
		where = "Telegram is calling you with a login code"
	case *tg.AuthSentCodeTypeEmailCode:
		where = "Telegram sent a login code to your login e-mail address"
	}
	fmt.Fprintln(os.Stderr, where+".")
	return ask("Login code: ")
}

func (prompter) Password(context.Context) (string, error) {
	return askSecret("Two-step verification password: ")
}

func (prompter) AcceptTermsOfService(context.Context, tg.HelpTermsOfService) error {
	return errors.New("this phone number has no Telegram account; create one in a Telegram app first")
}

func (prompter) SignUp(context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("this phone number has no Telegram account; create one in a Telegram app first")
}

func login(ctx context.Context, apiID, apiHash, file, phone string) error {
	id, hash, err := credentials(apiID, apiHash, true)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	c := client(id, hash, file)
	return c.Run(ctx, func(ctx context.Context) error {
		st, err := c.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !st.Authorized {
			if phone == "" {
				// Asked once here, so a restarted flow does not ask again.
				if phone, err = (prompter{}).Phone(ctx); err != nil {
					return err
				}
			}
			flow := auth.NewFlow(prompter{phone: phone}, auth.SendCodeOptions{})
			// AUTH_RESTART is Telegram asking for the same request again (an
			// internal error on its side); it usually passes on the next try.
			for attempt := 1; ; attempt++ {
				err = c.Auth().IfNecessary(ctx, flow)
				if err == nil {
					break
				}
				if !tgerr.Is(err, "AUTH_RESTART") || attempt == 5 {
					if tgerr.Is(err, "AUTH_RESTART") {
						return fmt.Errorf("sign-in failed: Telegram keeps answering AUTH_RESTART (its own internal error). Wait a few minutes and run `telegram-auth login` again: %w", err)
					}
					return fmt.Errorf("sign-in failed: %w", err)
				}
				fmt.Fprintf(os.Stderr, "Telegram asked to restart the sign-in (AUTH_RESTART); trying again (%d/4)…\n", attempt)
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(time.Duration(attempt) * 2 * time.Second):
				}
			}
			if st, err = c.Auth().Status(ctx); err != nil {
				return err
			}
		}
		// The storage writes 0600 already; make sure of it for a file that existed.
		if err := os.Chmod(file, 0o600); err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "\nSigned in as %s.\nSession saved to %s (mode 0600).\n\n", describe(st.User), file)
		fmt.Fprintln(os.Stderr, "Terraform now runs without prompts. This session shows under Telegram → Settings → Devices,")
		fmt.Fprintln(os.Stderr, "where it can be terminated at any time. For CI: `telegram-auth export` prints it for a secret.")
		return nil
	})
}

func status(ctx context.Context, apiID, apiHash, file string) error {
	id, hash, err := credentials(apiID, apiHash, false)
	if err != nil {
		return err
	}
	if _, err := os.Stat(file); err != nil {
		return fmt.Errorf("no session at %s: run `telegram-auth login`", file)
	}
	c := client(id, hash, file)
	return c.Run(ctx, func(ctx context.Context) error {
		st, err := c.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if !st.Authorized {
			return fmt.Errorf("the session at %s is not signed in (terminated or expired): run `telegram-auth login`", file)
		}
		fmt.Printf("Signed in as %s.\nSession file: %s\n", describe(st.User), file)
		return nil
	})
}

func export(file string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("no session at %s: run `telegram-auth login`", file)
	}
	if term.IsTerminal(int(os.Stdout.Fd())) {
		fmt.Fprintln(os.Stderr, "Refusing to print the session to a terminal: it gives full access to the account.")
		fmt.Fprintln(os.Stderr, "Pipe it straight into the secret store instead, for example:")
		fmt.Fprintln(os.Stderr, "  telegram-auth export | gh secret set TELEGRAM_SESSION --env <environment>")
		return errors.New("stdout is a terminal")
	}
	fmt.Println(tgclient.EncodeSession(data))
	return nil
}

func logout(ctx context.Context, apiID, apiHash, file string) error {
	id, hash, err := credentials(apiID, apiHash, false)
	if err != nil {
		return err
	}
	if _, err := os.Stat(file); err != nil {
		return fmt.Errorf("no session at %s", file)
	}
	c := client(id, hash, file)
	err = c.Run(ctx, func(ctx context.Context) error {
		st, err := c.Auth().Status(ctx)
		if err != nil {
			return err
		}
		if st.Authorized {
			if _, err := c.API().AuthLogOut(ctx); err != nil {
				return fmt.Errorf("ending the session at Telegram: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Session ended at Telegram and %s deleted. Copies of it (CI secrets) are now useless; remove them too.\n", file)
	return nil
}
