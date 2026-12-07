package command

import (
	"cmp"
	"errors"
	"fmt"

	"github.com/sparklecomputer/sparkle-cli/internal/credentials"
	"github.com/sparklecomputer/sparkle-go/sparkle"
	"github.com/spf13/cobra"
)

// diagnosis is what doctor found. Problem is empty when everything works.
type diagnosis struct {
	OK             bool   `json:"ok"`
	Version        string `json:"version"`
	BaseURL        string `json:"base_url"`
	KeySource      string `json:"key_source,omitzero"`
	OrganizationID string `json:"organization_id,omitzero"`
	SecretSource   string `json:"signing_secret_source,omitzero"`
	Problem        string `json:"problem,omitzero"`
}

func (a *app) doctor() *cobra.Command {
	return &cobra.Command{
		Use:     "doctor",
		Short:   "Check the settings in use and that the API answers",
		Example: "  sparkle doctor\n  sparkle doctor --live",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d := diagnosis{Version: a.version(), BaseURL: cmp.Or(a.Getenv("SPARKLE_BASE_URL"), sparkle.DefaultBaseURL)}
			var secretErr error
			d.SecretSource, secretErr = a.secretSource()
			k, err := a.findKey()
			if err == nil {
				d.KeySource = k.source
				var client *sparkle.Client
				if client, err = a.newClient(k); err == nil {
					var me *sparkle.Principal
					if me, err = client.Me.Get(cmd.Context()); err == nil {
						d.OrganizationID = me.OrganizationID
					}
				}
			}
			err = errors.Join(err, secretErr)
			d.OK = err == nil
			if err != nil {
				d.Problem = err.Error()
			}

			if a.out.JSON {
				if err := a.out.Object(d); err != nil || d.OK {
					return err
				}
				return errFailed
			}
			a.printSetting("Version", d.Version)
			a.printSetting("API", d.BaseURL)
			a.printSetting("API key", cmp.Or(d.KeySource, "none"))
			a.printSetting("Secret", cmp.Or(d.SecretSource, "unknown"))
			if err != nil {
				return err
			}
			a.out.Text("%s The API answers, for %s (%s)", a.out.Good("✓"), d.OrganizationID, k.environment())
			return nil
		},
	}
}

func (a *app) printSetting(name, value string) {
	a.out.Text("%s %s", a.out.Accent(fmt.Sprintf("%-13s", name)), value)
}

// secretSource is where the signing secret comes from.
func (a *app) secretSource() (string, error) {
	if a.Getenv("SPARKLE_WEBHOOK_SECRET") != "" {
		return "SPARKLE_WEBHOOK_SECRET", nil
	}
	store, err := a.store()
	if err != nil {
		return "", err
	}
	value, source, err := store.Get(credentials.WebhookSecret)
	if err != nil || value != "" {
		return source, err
	}
	return "none yet, made when first needed", nil
}
