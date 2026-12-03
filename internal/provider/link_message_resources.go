package provider

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

// ---- telegram_invite_link --------------------------------------------------

var (
	_ resource.Resource                   = (*inviteLinkResource)(nil)
	_ resource.ResourceWithConfigure      = (*inviteLinkResource)(nil)
	_ resource.ResourceWithImportState    = (*inviteLinkResource)(nil)
	_ resource.ResourceWithValidateConfig = (*inviteLinkResource)(nil)
)

type inviteLinkResource struct{ backend tgclient.Backend }

func newInviteLinkResource() resource.Resource { return &inviteLinkResource{} }

type inviteLinkModel struct {
	ID            types.String `tfsdk:"id"`
	GroupID       types.Int64  `tfsdk:"group_id"`
	Title         types.String `tfsdk:"title"`
	ExpireDate    types.String `tfsdk:"expire_date"`
	UsageLimit    types.Int64  `tfsdk:"usage_limit"`
	RequestNeeded types.Bool   `tfsdk:"request_needed"`
	Link          types.String `tfsdk:"link"`
}

func (r *inviteLinkResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_invite_link"
}

func (r *inviteLinkResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "An additional invite link of a supergroup. Destroying it **revokes** the link (and removes it from the group's list of revoked links); people who already joined stay.\n\n" +
			"The link is a credential — anyone holding it can join, or ask to join with `request_needed` — so `link` is sensitive and it is stored in Terraform state: keep the state encrypted and access-restricted.\n\n" +
			"A link revoked in Telegram is planned for re-creation, with a new URL. A link that merely expired or ran out of uses stays as it is. " +
			"The group's primary link (the one shown in its profile) is not managed here.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed: true, Sensitive: true,
				MarkdownDescription: "The link itself.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"group_id": groupIDAttribute(),
			"title": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				MarkdownDescription: "Label shown to administrators in the list of links, e.g. who it was made for. At most 32 characters.",
				Validators:          []validator.String{stringvalidator.LengthAtMost(32)},
			},
			"expire_date": schema.StringAttribute{
				Optional:            true,
				MarkdownDescription: "When the link stops working, as RFC 3339 (`2026-12-31T00:00:00Z`). Unset = never.",
			},
			"usage_limit": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(0),
				MarkdownDescription: "How many people may join with the link; `0` = unlimited. Cannot be combined with `request_needed`.",
				Validators:          []validator.Int64{int64validator.Between(0, 99999)},
			},
			"request_needed": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "People who open the link send a join request that an administrator approves, instead of joining at once.",
			},
			"link": schema.StringAttribute{
				Computed: true, Sensitive: true,
				MarkdownDescription: "The invite URL (`https://t.me/+…`).",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *inviteLinkResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *inviteLinkResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg inviteLinkModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.RequestNeeded.ValueBool() && cfg.UsageLimit.ValueInt64() > 0 {
		resp.Diagnostics.AddAttributeError(path.Root("usage_limit"), "usage_limit cannot be combined with request_needed",
			"Telegram does not count uses of a link whose joins are approved by hand. Drop one of the two.")
	}
	if !cfg.ExpireDate.IsNull() && !cfg.ExpireDate.IsUnknown() {
		if _, err := time.Parse(time.RFC3339, cfg.ExpireDate.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("expire_date"), "Invalid expire_date", "Expected RFC 3339, e.g. 2026-12-31T00:00:00Z.")
		}
	}
}

func expireUnix(v types.String) int64 {
	if v.IsNull() || v.IsUnknown() {
		return 0
	}
	t, err := time.Parse(time.RFC3339, v.ValueString())
	if err != nil {
		return 0
	}
	return t.Unix()
}

func (m inviteLinkModel) params() tgclient.InviteLinkParams {
	return tgclient.InviteLinkParams{
		Title: m.Title.ValueString(), ExpireDate: expireUnix(m.ExpireDate),
		UsageLimit: int(m.UsageLimit.ValueInt64()), RequestNeeded: m.RequestNeeded.ValueBool(),
	}
}

// inviteState keeps the configured spelling of expire_date while it still
// names the instant Telegram reports.
func inviteState(groupID int64, l tgclient.InviteLink, prevExpire types.String) inviteLinkModel {
	expire := types.StringNull()
	if l.ExpireDate != 0 {
		expire = types.StringValue(time.Unix(l.ExpireDate, 0).UTC().Format(time.RFC3339))
		if expireUnix(prevExpire) == l.ExpireDate {
			expire = prevExpire
		}
	}
	return inviteLinkModel{
		ID: types.StringValue(l.Link), GroupID: types.Int64Value(groupID), Title: types.StringValue(l.Title), ExpireDate: expire,
		UsageLimit: types.Int64Value(int64(l.UsageLimit)), RequestNeeded: types.BoolValue(l.RequestNeeded), Link: types.StringValue(l.Link),
	}
}

func (r *inviteLinkResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan inviteLinkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	l, err := r.backend.CreateInviteLink(ctx, plan.GroupID.ValueInt64(), plan.params())
	if err != nil {
		addError(&resp.Diagnostics, "Could not create the invite link", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, inviteState(plan.GroupID.ValueInt64(), l, plan.ExpireDate))...)
}

func (r *inviteLinkResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state inviteLinkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	l, err := r.backend.GetInviteLink(ctx, state.GroupID.ValueInt64(), state.Link.ValueString())
	if notFound(err) || (err == nil && l.Revoked) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the invite link", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, inviteState(state.GroupID.ValueInt64(), l, state.ExpireDate))...)
}

func (r *inviteLinkResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state inviteLinkModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	l, err := r.backend.UpdateInviteLink(ctx, state.GroupID.ValueInt64(), state.Link.ValueString(), plan.params())
	if err != nil {
		addError(&resp.Diagnostics, "Could not change the invite link", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, inviteState(state.GroupID.ValueInt64(), l, plan.ExpireDate))...)
}

func (r *inviteLinkResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state inviteLinkModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.backend.RevokeInviteLink(ctx, state.GroupID.ValueInt64(), state.Link.ValueString()); err != nil {
		addError(&resp.Diagnostics, "Could not revoke the invite link", err)
	}
}

func (r *inviteLinkResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	groupID, link, err := splitID(req.ID)
	if err != nil {
		// Never echo the id: it contains the link.
		resp.Diagnostics.AddError("Invalid import id", "Import an invite link as <group_id>/<link>, e.g. 2234567890/https://t.me/+AbCdEf.")
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group_id"), groupID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("link"), link)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), link)...)
}

// ---- telegram_pinned_message -----------------------------------------------

var (
	_ resource.Resource                = (*pinnedMessageResource)(nil)
	_ resource.ResourceWithConfigure   = (*pinnedMessageResource)(nil)
	_ resource.ResourceWithImportState = (*pinnedMessageResource)(nil)
)

type pinnedMessageResource struct{ backend tgclient.Backend }

func newPinnedMessageResource() resource.Resource { return &pinnedMessageResource{} }

type pinnedMessageModel struct {
	ID              types.String `tfsdk:"id"`
	GroupID         types.Int64  `tfsdk:"group_id"`
	TopicID         types.Int64  `tfsdk:"topic_id"`
	Text            types.String `tfsdk:"text"`
	Pinned          types.Bool   `tfsdk:"pinned"`
	Notify          types.Bool   `tfsdk:"notify"`
	DeleteOnDestroy types.Bool   `tfsdk:"delete_message_on_destroy"`
	MessageID       types.Int64  `tfsdk:"message_id"`
}

func (r *pinnedMessageResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_pinned_message"
}

func (r *pinnedMessageResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A text message sent by the provider's account and kept pinned — group rules, a topic's purpose, where to find things.\n\n" +
			"Changing `text` edits the message in place; a message unpinned or edited by hand is put back on the next apply; a deleted one is sent again. " +
			"Destroying the resource unpins the message and, unless `delete_message_on_destroy = true`, leaves it in the chat.\n\n" +
			"Limits: plain text only (no formatting, media or buttons), at most 4096 characters; only messages the account sent itself can be managed, so a message cannot be moved between topics (changing `topic_id` sends a new one). " +
			"The message is sent silently.",
		Attributes: map[string]schema.Attribute{
			"id":       idAttribute("<group_id>/<message_id>"),
			"group_id": groupIDAttribute(),
			"topic_id": schema.Int64Attribute{
				Optional:            true,
				MarkdownDescription: "Topic to post in (`telegram_topic.<name>.topic_id`). Unset = the General topic, or the chat itself in a group without topics.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
			},
			"text": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Message text.",
				Validators:          []validator.String{stringvalidator.UTF8LengthBetween(1, 4096)},
			},
			"pinned": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "Keep the message pinned. `false` keeps the message but unpinned.",
			},
			"notify": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Notify all members when the message is pinned.",
			},
			"delete_message_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "On destroy, delete the message instead of only unpinning it.",
			},
			"message_id": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Id of the message within the group.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
		},
	}
}

func (r *pinnedMessageResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func pinnedState(groupID int64, m tgclient.Message, prev pinnedMessageModel) pinnedMessageModel {
	out := prev
	out.ID = types.StringValue(joinID(groupID, m.ID))
	out.GroupID = types.Int64Value(groupID)
	out.MessageID = types.Int64Value(int64(m.ID))
	out.Text = types.StringValue(m.Text)
	out.Pinned = types.BoolValue(m.Pinned)
	if m.TopicID != 0 && (out.TopicID.IsNull() || out.TopicID.IsUnknown()) {
		out.TopicID = types.Int64Value(int64(m.TopicID))
	}
	if out.TopicID.IsUnknown() {
		out.TopicID = types.Int64Null()
	}
	if out.Notify.IsNull() || out.Notify.IsUnknown() {
		out.Notify = types.BoolValue(false)
	}
	if out.DeleteOnDestroy.IsNull() || out.DeleteOnDestroy.IsUnknown() {
		out.DeleteOnDestroy = types.BoolValue(false)
	}
	return out
}

func (r *pinnedMessageResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan pinnedMessageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID := plan.GroupID.ValueInt64()
	msg, err := r.backend.SendMessage(ctx, groupID, int(plan.TopicID.ValueInt64()), plan.Text.ValueString())
	if err != nil {
		addError(&resp.Diagnostics, "Could not send the message", err)
		return
	}
	if plan.Pinned.ValueBool() {
		if err := r.backend.SetPinned(ctx, groupID, msg.ID, true, plan.Notify.ValueBool()); err != nil {
			// Do not leave an unpinned copy behind for the next apply to duplicate.
			detail := err.Error()
			if delErr := r.backend.DeleteMessage(ctx, groupID, msg.ID); delErr != nil {
				detail += fmt.Sprintf("\n\nThe message (id %d) was sent and could not be deleted again: %s. Delete it in Telegram before applying again.", msg.ID, delErr)
			} else {
				detail += "\n\nThe message that had just been sent was deleted again."
			}
			resp.Diagnostics.AddError("Could not pin the message", detail)
			return
		}
		msg.Pinned = true
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, pinnedState(groupID, msg, plan))...)
}

func (r *pinnedMessageResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state pinnedMessageModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	msg, err := r.backend.GetMessage(ctx, state.GroupID.ValueInt64(), int(state.MessageID.ValueInt64()))
	if notFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the message", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, pinnedState(state.GroupID.ValueInt64(), msg, state))...)
}

func (r *pinnedMessageResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state pinnedMessageModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, id := state.GroupID.ValueInt64(), int(state.MessageID.ValueInt64())
	if plan.Text.ValueString() != state.Text.ValueString() {
		if err := r.backend.EditMessage(ctx, groupID, id, plan.Text.ValueString()); err != nil {
			addError(&resp.Diagnostics, "Could not edit the message", err)
			return
		}
	}
	if plan.Pinned.ValueBool() != state.Pinned.ValueBool() {
		if err := r.backend.SetPinned(ctx, groupID, id, plan.Pinned.ValueBool(), plan.Notify.ValueBool()); err != nil {
			addError(&resp.Diagnostics, "Could not change the pin", err)
			return
		}
	}
	msg, err := r.backend.GetMessage(ctx, groupID, id)
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the message", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, pinnedState(groupID, msg, plan))...)
}

func (r *pinnedMessageResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state pinnedMessageModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, id := state.GroupID.ValueInt64(), int(state.MessageID.ValueInt64())
	if state.DeleteOnDestroy.ValueBool() {
		if err := r.backend.DeleteMessage(ctx, groupID, id); err != nil {
			addError(&resp.Diagnostics, "Could not delete the message", err)
		}
		return
	}
	if err := r.backend.SetPinned(ctx, groupID, id, false, false); err != nil && !notFound(err) {
		addError(&resp.Diagnostics, "Could not unpin the message", err)
	}
}

func (r *pinnedMessageResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	groupID, rest, err := splitID(req.ID)
	var id int64
	if err == nil {
		id, err = strconv.ParseInt(rest, 10, 32)
	}
	if err != nil || id < 1 {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import a pinned message as <group_id>/<message_id>. %v", err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group_id"), groupID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("message_id"), id)...)
}
