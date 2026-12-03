package provider

import (
	"context"
	"fmt"
	"strconv"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

// groupIDAttribute is the group_id every per-group resource takes.
func groupIDAttribute() schema.Int64Attribute {
	return schema.Int64Attribute{
		Required:            true,
		MarkdownDescription: "The supergroup: `telegram_group.<name>.id` (the channel id, not the `-100…` chat id).",
		Validators:          []validator.Int64{int64validator.AtLeast(1)},
		PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
	}
}

func userIDAttribute() schema.Int64Attribute {
	return schema.Int64Attribute{
		Required:            true,
		MarkdownDescription: "The user's Telegram id. Take it from the `telegram_user` data source: an account can only address users it has looked up or already shares a chat with.",
		Validators:          []validator.Int64{int64validator.AtLeast(1)},
		PlanModifiers:       []planmodifier.Int64{int64planmodifier.RequiresReplace()},
	}
}

func idAttribute(format string) schema.StringAttribute {
	return schema.StringAttribute{
		Computed:            true,
		MarkdownDescription: "`" + format + "`.",
		PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
	}
}

// importGroupUser parses "<group_id>/<user_id>".
func importGroupUser(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	groupID, rest, err := splitID(req.ID)
	var userID int64
	if err == nil {
		userID, err = strconv.ParseInt(rest, 10, 64)
	}
	if err != nil || userID < 1 {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import as <group_id>/<user_id>. %v", err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group_id"), groupID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("user_id"), userID)...)
}

// ---- telegram_member -------------------------------------------------------

var (
	_ resource.Resource                = (*memberResource)(nil)
	_ resource.ResourceWithConfigure   = (*memberResource)(nil)
	_ resource.ResourceWithImportState = (*memberResource)(nil)
)

type memberResource struct{ backend tgclient.Backend }

func newMemberResource() resource.Resource { return &memberResource{} }

type memberModel struct {
	ID           types.String `tfsdk:"id"`
	GroupID      types.Int64  `tfsdk:"group_id"`
	UserID       types.Int64  `tfsdk:"user_id"`
	BanOnDestroy types.Bool   `tfsdk:"ban_on_destroy"`
	Status       types.String `tfsdk:"status"`
}

func (r *memberResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_member"
}

func (r *memberResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Membership of one user (or bot) in a supergroup.\n\n" +
			"Creating it **adds the user directly** — they are not asked. Telegram decides whether that is allowed, and the provider cannot override it:\n\n" +
			"* the user's privacy setting *Who can add me to groups* may forbid it; the apply then fails and says so — send them a `telegram_invite_link` instead;\n" +
			"* an account that adds many people in a short time is rate-limited (`PEER_FLOOD`), sometimes for days;\n" +
			"* a user that is already in the group is simply adopted.\n\n" +
			"Destroying it removes the user from the group. With `ban_on_destroy = true` they are also banned, so no existing invite link lets them back in — the setting for offboarding.\n\n" +
			"If the user leaves on their own, the next plan proposes adding them again.",
		Attributes: map[string]schema.Attribute{
			"id":       idAttribute("<group_id>/<user_id>"),
			"group_id": groupIDAttribute(),
			"user_id":  userIDAttribute(),
			"ban_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "On destroy, ban the user instead of only removing them. A banned user cannot rejoin by invite link until unbanned in Telegram.",
			},
			"status": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`member`, `administrator`, `creator` or `restricted`.",
			},
		},
	}
}

func (r *memberResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func memberState(groupID int64, m tgclient.Member, ban types.Bool) memberModel {
	if ban.IsNull() || ban.IsUnknown() {
		ban = types.BoolValue(false)
	}
	return memberModel{
		ID: types.StringValue(joinID(groupID, m.UserID)), GroupID: types.Int64Value(groupID), UserID: types.Int64Value(m.UserID),
		BanOnDestroy: ban, Status: types.StringValue(m.Status),
	}
}

func (r *memberResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan memberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, userID := plan.GroupID.ValueInt64(), plan.UserID.ValueInt64()
	if err := r.backend.AddMember(ctx, groupID, userID); err != nil {
		addError(&resp.Diagnostics, "Could not add the member", err)
		return
	}
	m, err := r.backend.GetMember(ctx, groupID, userID)
	if err != nil {
		addError(&resp.Diagnostics, "The user was added, but the membership could not be read back", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, memberState(groupID, m, plan.BanOnDestroy))...)
}

func (r *memberResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state memberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.backend.GetMember(ctx, state.GroupID.ValueInt64(), state.UserID.ValueInt64())
	if notFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the membership", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, memberState(state.GroupID.ValueInt64(), m, state.BanOnDestroy))...)
}

func (r *memberResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	// Only ban_on_destroy can change in place; it lives in state alone.
	var plan memberModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.backend.GetMember(ctx, plan.GroupID.ValueInt64(), plan.UserID.ValueInt64())
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the membership", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, memberState(plan.GroupID.ValueInt64(), m, plan.BanOnDestroy))...)
}

func (r *memberResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state memberModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.backend.RemoveMember(ctx, state.GroupID.ValueInt64(), state.UserID.ValueInt64(), state.BanOnDestroy.ValueBool()); err != nil {
		addError(&resp.Diagnostics, "Could not remove the member", err)
	}
}

func (r *memberResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importGroupUser(ctx, req, resp)
}

// ---- telegram_admin --------------------------------------------------------

var (
	_ resource.Resource                = (*adminResource)(nil)
	_ resource.ResourceWithConfigure   = (*adminResource)(nil)
	_ resource.ResourceWithImportState = (*adminResource)(nil)
)

type adminResource struct{ backend tgclient.Backend }

func newAdminResource() resource.Resource { return &adminResource{} }

type adminModel struct {
	ID               types.String `tfsdk:"id"`
	GroupID          types.Int64  `tfsdk:"group_id"`
	UserID           types.Int64  `tfsdk:"user_id"`
	CustomTitle      types.String `tfsdk:"custom_title"`
	ChangeInfo       types.Bool   `tfsdk:"change_info"`
	DeleteMessages   types.Bool   `tfsdk:"delete_messages"`
	BanUsers         types.Bool   `tfsdk:"ban_users"`
	InviteUsers      types.Bool   `tfsdk:"invite_users"`
	PinMessages      types.Bool   `tfsdk:"pin_messages"`
	ManageTopics     types.Bool   `tfsdk:"manage_topics"`
	ManageVideoChats types.Bool   `tfsdk:"manage_video_chats"`
	AddAdmins        types.Bool   `tfsdk:"add_admins"`
	Anonymous        types.Bool   `tfsdk:"anonymous"`
}

func (r *adminResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_admin"
}

func rightAttr(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(false), MarkdownDescription: desc}
}

func (r *adminResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Administrator rights of one user (or bot) in a supergroup. Every right defaults to `false`; an administrator with none of them is still listed as an administrator and can carry a custom title.\n\n" +
			"The user must already be a member (`telegram_member`); a bot is added by the promotion itself. Destroying the resource demotes the user to an ordinary member — it does not remove them.\n\n" +
			"Limits set by Telegram: the group's creator cannot be managed (ownership is transferred in the app, with the owner's 2FA password); " +
			"an account can only grant rights it holds itself, and can only change administrators it promoted unless it is the creator.",
		Attributes: map[string]schema.Attribute{
			"id":       idAttribute("<group_id>/<user_id>"),
			"group_id": groupIDAttribute(),
			"user_id":  userIDAttribute(),
			"custom_title": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				MarkdownDescription: "Title shown next to the administrator's name instead of *admin*. At most 16 characters, no emoji.",
				Validators:          []validator.String{stringvalidator.LengthAtMost(16)},
			},
			"change_info":        rightAttr("Change the group's name, photo and description."),
			"delete_messages":    rightAttr("Delete other people's messages."),
			"ban_users":          rightAttr("Remove, ban and restrict members."),
			"invite_users":       rightAttr("Add members and manage invite links."),
			"pin_messages":       rightAttr("Pin messages."),
			"manage_topics":      rightAttr("Create, rename, close and delete topics; post in closed topics."),
			"manage_video_chats": rightAttr("Start and manage video chats."),
			"add_admins":         rightAttr("Appoint administrators (with at most the rights held here)."),
			"anonymous":          rightAttr("Post as the group itself rather than under their own name."),
		},
	}
}

func (r *adminResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (m adminModel) rights() tgclient.AdminRights {
	return tgclient.AdminRights{
		ChangeInfo: m.ChangeInfo.ValueBool(), DeleteMessages: m.DeleteMessages.ValueBool(), BanUsers: m.BanUsers.ValueBool(),
		InviteUsers: m.InviteUsers.ValueBool(), PinMessages: m.PinMessages.ValueBool(), ManageTopics: m.ManageTopics.ValueBool(),
		ManageCall: m.ManageVideoChats.ValueBool(), AddAdmins: m.AddAdmins.ValueBool(), Anonymous: m.Anonymous.ValueBool(),
	}
}

func adminState(groupID int64, m tgclient.Member) adminModel {
	return adminModel{
		ID: types.StringValue(joinID(groupID, m.UserID)), GroupID: types.Int64Value(groupID), UserID: types.Int64Value(m.UserID),
		CustomTitle:      types.StringValue(m.Rank),
		ChangeInfo:       types.BoolValue(m.Rights.ChangeInfo),
		DeleteMessages:   types.BoolValue(m.Rights.DeleteMessages),
		BanUsers:         types.BoolValue(m.Rights.BanUsers),
		InviteUsers:      types.BoolValue(m.Rights.InviteUsers),
		PinMessages:      types.BoolValue(m.Rights.PinMessages),
		ManageTopics:     types.BoolValue(m.Rights.ManageTopics),
		ManageVideoChats: types.BoolValue(m.Rights.ManageCall),
		AddAdmins:        types.BoolValue(m.Rights.AddAdmins),
		Anonymous:        types.BoolValue(m.Rights.Anonymous),
	}
}

// apply promotes the user and returns what Telegram then reports.
func (r *adminResource) apply(ctx context.Context, plan adminModel) (tgclient.Member, error) {
	groupID, userID := plan.GroupID.ValueInt64(), plan.UserID.ValueInt64()
	if current, err := r.backend.GetMember(ctx, groupID, userID); err == nil && current.Status == tgclient.StatusCreator {
		return tgclient.Member{}, fmt.Errorf("user %d is the creator of the group: the creator has every right and cannot be managed as an administrator", userID)
	}
	if err := r.backend.SetAdmin(ctx, groupID, userID, plan.rights(), plan.CustomTitle.ValueString()); err != nil {
		return tgclient.Member{}, err
	}
	return r.backend.GetMember(ctx, groupID, userID)
}

func (r *adminResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan adminModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.apply(ctx, plan)
	if err != nil {
		addError(&resp.Diagnostics, "Could not appoint the administrator", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, adminState(plan.GroupID.ValueInt64(), m))...)
}

func (r *adminResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state adminModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.backend.GetMember(ctx, state.GroupID.ValueInt64(), state.UserID.ValueInt64())
	if notFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the administrator", err)
		return
	}
	switch m.Status {
	case tgclient.StatusAdmin:
		resp.Diagnostics.Append(resp.State.Set(ctx, adminState(state.GroupID.ValueInt64(), m))...)
	case tgclient.StatusCreator:
		resp.Diagnostics.AddError("The group's creator cannot be managed as an administrator",
			fmt.Sprintf("User %d is the creator of group %d. Remove this resource from the configuration (terraform state rm).", m.UserID, state.GroupID.ValueInt64()))
	default:
		// Demoted outside Terraform: plan to promote again.
		resp.State.RemoveResource(ctx)
	}
}

func (r *adminResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan adminModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	m, err := r.apply(ctx, plan)
	if err != nil {
		addError(&resp.Diagnostics, "Could not change the administrator's rights", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, adminState(plan.GroupID.ValueInt64(), m))...)
}

func (r *adminResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state adminModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.backend.RemoveAdmin(ctx, state.GroupID.ValueInt64(), state.UserID.ValueInt64()); err != nil {
		addError(&resp.Diagnostics, "Could not remove the administrator's rights", err)
	}
}

func (r *adminResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	importGroupUser(ctx, req, resp)
}
