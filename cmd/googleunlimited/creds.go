package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"

	"googleunlimited/internal/redact"
	"googleunlimited/internal/secure"
	"googleunlimited/internal/ui"
	"googleunlimited/internal/uploader"
)

func isTerminal() bool { return term.IsTerminal(int(os.Stdin.Fd())) }

func (c *cli) cmdCreds(args []string) error {
	if err := uploader.LoadAccounts(c.paths.Config); err != nil {
		return err
	}
	defer secure.OwnerOnly(c.paths.Config)
	if len(args) == 0 {
		if isTerminal() {
			return c.credsMenu()
		}
		args = []string{"list"}
	}
	switch strings.ToLower(args[0]) {
	case "list", "ls":
		c.listAccounts()
	case "add":
		value := ""
		if len(args) > 1 && args[1] != "-" {
			value = args[1]
		} else if len(args) > 1 {
			v, err := readSecretLine(os.Stdin)
			if err != nil {
				return err
			}
			value = v
		} else {
			v, err := readHidden()
			if err != nil {
				return err
			}
			value = v
		}
		return c.addAccount(value)
	case "set", "select":
		if len(args) < 2 {
			return fmt.Errorf("usage: creds set <email>")
		}
		acc, err := uploader.SelectAccount(args[1])
		if err != nil {
			return err
		}
		c.con.Println(ui.Green, "[OK] Active account: "+acc)
	case "remove", "rm":
		if len(args) < 2 {
			return fmt.Errorf("usage: creds remove <email>")
		}
		if err := uploader.RemoveAccount(args[1]); err != nil {
			return err
		}
		c.con.Println(ui.Green, "[OK] Removed account "+args[1])
	default:
		return fmt.Errorf("unknown creds command %q (list, add, set, remove)", args[0])
	}
	return nil
}

// accountLines lists the accounts (coloured on a terminal) for the menu header.
func (c *cli) accountLines() []string {
	emails, sel := uploader.Accounts()
	if len(emails) == 0 {
		return []string{c.col(ui.Yellow, "No Google accounts yet. Add one with: googleunlimited creds add")}
	}
	lines := []string{c.col(ui.Cyan, "Google accounts (* = active):")}
	for _, e := range emails {
		mark, col := "  ", ui.Gray
		if strings.EqualFold(e, sel) {
			mark, col = "* ", ui.Green
		}
		lines = append(lines, c.col(col, "  "+mark+e))
	}
	return lines
}

func (c *cli) listAccounts() {
	for _, l := range c.accountLines() {
		c.con.Println("", l)
	}
}

func (c *cli) addAccount(value string) error {
	if value == "" {
		return fmt.Errorf("no token given")
	}
	c.con.Println(ui.Gray, "Signing in to Google...")
	email, err := uploader.AddAccount(value)
	if err != nil {
		return fmt.Errorf("sign-in failed: %s", redact.Error(err))
	}
	c.con.Println(ui.Green, "[OK] Account "+email+" connected and selected.")
	return nil
}

// readHidden asks for the oauth_token without echoing it.
func readHidden() (string, error) {
	if !isTerminal() {
		return readSecretLine(os.Stdin)
	}
	fmt.Println("Paste the oauth_token cookie value (input is hidden), then press Enter.")
	fmt.Println("How to get it: open https://accounts.google.com/EmbeddedSetup, sign in, click")
	fmt.Println("'I agree' (the page keeps loading - that is normal), then copy the cookie")
	fmt.Println("'oauth_token' from the browser's developer tools (F12 > Application > Cookies).")
	fmt.Print("oauth_token: ")
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

func readSecretLine(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, 64*1024)).ReadString('\n')
	if err != nil && err != io.EOF {
		return "", err
	}
	v := strings.TrimSpace(line)
	if v == "" {
		return "", fmt.Errorf("no value received on standard input")
	}
	return v, nil
}

func (c *cli) credsMenu() error {
	for {
		header := []string{
			c.col(ui.Cyan, rule),
			c.col(ui.Green, "  *  Google Accounts"),
			c.col(ui.Gray, "  Config: "+c.paths.Config),
			c.col(ui.Cyan, rule),
		}
		header = append(header, c.accountLines()...)
		header = append(header, "")
		items := []ui.MenuItem{
			{Key: 'A', Label: "[A] Add an account (sign in with an oauth_token)"},
			{Key: 'S', Label: "[S] Switch the active account"},
			{Key: 'R', Label: "[R] Remove an account"},
			{Key: '0', Label: "[0] Done / Back"},
		}
		switch strings.ToUpper(c.pickCustom(header, items, "back")) {
		case "0":
			return nil
		case "A":
			v, err := readHidden()
			if err == nil {
				err = c.addAccount(v)
			}
			if err != nil {
				c.con.Println(ui.Red, "[ERROR] "+err.Error())
			}
			pause(2)
		case "S":
			if e := prompt("E-mail address (or part of it): "); e != "" {
				if acc, err := uploader.SelectAccount(e); err != nil {
					c.con.Println(ui.Red, "[ERROR] "+err.Error())
				} else {
					c.con.Println(ui.Green, "[OK] Active account: "+acc)
				}
				pause(1)
			}
		case "R":
			if e := prompt("E-mail address to remove: "); e != "" {
				if err := uploader.RemoveAccount(e); err != nil {
					c.con.Println(ui.Red, "[ERROR] "+err.Error())
				} else {
					c.con.Println(ui.Green, "[OK] Removed "+e)
				}
				pause(1)
			}
		}
	}
}
