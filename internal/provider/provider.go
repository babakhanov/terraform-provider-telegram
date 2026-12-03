// Package provider implements the Terraform provider for Telegram.
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

var _ provider.Provider = (*telegramProvider)(nil)

type telegramProvider struct {
	version string
	backend tgclient.Backend // set by tests; nil = MTProto from the configuration
}

type providerModel struct {
	APIID        types.Int64  `tfsdk:"api_id"`
	APIHash      types.String `tfsdk:"api_hash"`
	Session      types.String `tfsdk:"session"`
	SessionFile  types.String `tfsdk:"session_file"`
	MaxFloodWait types.Int64  `tfsdk:"max_flood_wait"`
}

// New returns the provider.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &telegramProvider{version: version} }
}

// NewWithBackend returns the provider running against the given backend
// instead of Telegram. For tests.
func NewWithBackend(version string, backend tgclient.Backend) func() provider.Provider {
	return func() provider.Provider { return &telegramProvider{version: version, backend: backend} }
}

func (p *telegramProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "telegram"
	resp.Version = p.version
}

func (p *telegramProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Manages Telegram supergroups — forum topics, members, administrators, invite links and pinned messages — " +
			"through the MTProto API, acting as a **user account** (a bot cannot create groups or list topics).\n\n" +
			"Sign in once with the `telegram-auth` utility; after that the provider runs non-interactively from the saved session. " +
			"The session is read from the environment or a file, never from Terraform state.",
		Attributes: map[string]schema.Attribute{
			"api_id": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Telegram API id from <https://my.telegram.org> → *API development tools*. Environment: `TELEGRAM_API_ID`.",
			},
			"api_hash": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "Telegram API hash that belongs to `api_id`. Environment: `TELEGRAM_API_HASH`.",
			},
			"session": schema.StringAttribute{
				Optional:            true,
				Sensitive:           true,
				MarkdownDescription: "The MTProto session itself, as printed by `telegram-auth export` (base64). Meant for CI, from a secret store. Environment: `TELEGRAM_SESSION`. Takes precedence over `session_file`. **It gives full access to the account.**",
			},
			"session_file": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "Path to the session file written by `telegram-auth login`. Environment: `TELEGRAM_SESSION_FILE`. Default: `terraform-provider-telegram/session.json` in the user's configuration directory. Must not be readable by other users.",
			},
			"max_flood_wait": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Longest `FLOOD_WAIT` (seconds) the provider sleeps through and retries; a longer wait is an error. Environment: `TELEGRAM_MAX_FLOOD_WAIT`. Default: `300`.",
			},
		},
	}
}

func (p *telegramProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	if p.backend != nil {
		resp.ResourceData, resp.DataSourceData = p.backend, p.backend
		return
	}
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	for name, v := range map[string]interface{ IsUnknown() bool }{
		"api_id": cfg.APIID, "api_hash": cfg.APIHash, "session": cfg.Session, "session_file": cfg.SessionFile, "max_flood_wait": cfg.MaxFloodWait,
	} {
		if v.IsUnknown() {
			resp.Diagnostics.AddAttributeError(path.Root(name), "Unknown provider setting",
				"The value is not known until apply. Provider settings must be known when planning: use a variable or the environment.")
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}

	opts := tgclient.Options{
		APIHash:     firstNonEmpty(cfg.APIHash.ValueString(), os.Getenv("TELEGRAM_API_HASH")),
		Session:     firstNonEmpty(cfg.Session.ValueString(), os.Getenv("TELEGRAM_SESSION")),
		SessionFile: firstNonEmpty(cfg.SessionFile.ValueString(), os.Getenv("TELEGRAM_SESSION_FILE")),
	}
	apiID := cfg.APIID.ValueInt64()
	if apiID == 0 {
		if env := strings.TrimSpace(os.Getenv("TELEGRAM_API_ID")); env != "" {
			n, err := strconv.ParseInt(env, 10, 32)
			if err != nil {
				resp.Diagnostics.AddError("Invalid TELEGRAM_API_ID", "TELEGRAM_API_ID must be a number.")
				return
			}
			apiID = n
		}
	}
	opts.APIID = int(apiID)
	wait := cfg.MaxFloodWait.ValueInt64()
	if wait == 0 {
		if env := strings.TrimSpace(os.Getenv("TELEGRAM_MAX_FLOOD_WAIT")); env != "" {
			n, err := strconv.ParseInt(env, 10, 32)
			if err != nil || n < 0 {
				resp.Diagnostics.AddError("Invalid TELEGRAM_MAX_FLOOD_WAIT", "TELEGRAM_MAX_FLOOD_WAIT must be a number of seconds.")
				return
			}
			wait = n
		}
	}
	opts.MaxFloodWait = time.Duration(wait) * time.Second

	if opts.APIID == 0 || opts.APIHash == "" {
		resp.Diagnostics.AddError("Telegram API credentials are missing",
			"Set api_id and api_hash (or TELEGRAM_API_ID and TELEGRAM_API_HASH). They are created once per account at https://my.telegram.org → API development tools.")
		return
	}
	// Sign-in is checked here rather than by the first resource that needs
	// Telegram: a plan that only creates things reads nothing, and must not
	// look healthy with a missing or revoked session.
	backend := tgclient.NewMTProto(opts)
	if _, err := backend.Self(ctx); err != nil {
		_ = backend.Close()
		addError(&resp.Diagnostics, "Could not connect to Telegram", err)
		return
	}
	resp.ResourceData, resp.DataSourceData = backend, backend
}

func (p *telegramProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newGroupResource, newTopicResource, newMemberResource, newAdminResource, newInviteLinkResource, newPinnedMessageResource,
	}
}

func (p *telegramProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newGroupDataSource, newGroupMembersDataSource, newTopicDataSource, newTopicsDataSource, newTopicIconsDataSource, newUserDataSource,
	}
}

// ---- shared helpers --------------------------------------------------------

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// backendFrom picks the backend out of ProviderData.
func backendFrom(data any, diags *diag.Diagnostics) tgclient.Backend {
	if data == nil {
		return nil // provider not configured yet (validation)
	}
	b, ok := data.(tgclient.Backend)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("expected a Telegram backend, got %T: this is a bug in the provider", data))
		return nil
	}
	return b
}

func notFound(err error) bool { return errors.Is(err, tgclient.ErrNotFound) }

// addError reports a Telegram error under a summary a reader can act on.
func addError(diags *diag.Diagnostics, summary string, err error) {
	if errors.Is(err, tgclient.ErrUnauthorized) {
		diags.AddError("Telegram session is not signed in",
			err.Error()+"\n\nRun `telegram-auth login` with the same TELEGRAM_API_ID / TELEGRAM_API_HASH, then point the provider at the session (session_file, or TELEGRAM_SESSION in CI).")
		return
	}
	diags.AddError(summary, err.Error())
}

// splitID parses "<group>/<n>" import ids. The group may be given either as
// the channel id or as the Bot API chat id (-100…).
func splitID(id string) (group int64, rest string, err error) {
	head, tail, ok := strings.Cut(id, "/")
	if !ok || tail == "" {
		return 0, "", fmt.Errorf("expected <group_id>/<id>, got %q", id)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(head), 10, 64)
	if err != nil {
		return 0, "", fmt.Errorf("group id %q is not a number", head)
	}
	group, err = tgclient.NormalizeGroupID(n)
	return group, tail, err
}

func joinID(group int64, rest any) string { return fmt.Sprintf("%d/%v", group, rest) }
