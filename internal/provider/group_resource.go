package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/objectplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-framework/types/basetypes"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

var (
	_ resource.Resource                   = (*groupResource)(nil)
	_ resource.ResourceWithConfigure      = (*groupResource)(nil)
	_ resource.ResourceWithImportState    = (*groupResource)(nil)
	_ resource.ResourceWithValidateConfig = (*groupResource)(nil)
	_ resource.ResourceWithModifyPlan     = (*groupResource)(nil)
)

type groupResource struct{ backend tgclient.Backend }

func newGroupResource() resource.Resource { return &groupResource{} }

type groupModel struct {
	ID                 types.Int64  `tfsdk:"id"`
	ChatID             types.Int64  `tfsdk:"chat_id"`
	Title              types.String `tfsdk:"title"`
	Description        types.String `tfsdk:"description"`
	Forum              types.Bool   `tfsdk:"forum"`
	SlowModeSeconds    types.Int64  `tfsdk:"slow_mode_seconds"`
	HistoryVisible     types.Bool   `tfsdk:"history_visible_to_new_members"`
	ProtectedContent   types.Bool   `tfsdk:"protected_content"`
	Permissions        types.Object `tfsdk:"permissions"`
	DeletionProtection types.Bool   `tfsdk:"deletion_protection"`
	Photo              types.String `tfsdk:"photo"`
	PhotoSHA256        types.String `tfsdk:"photo_sha256"`
	PhotoID            types.Int64  `tfsdk:"photo_id"`
}

// maxPhotoBytes is far above any sensible group photo and well below what
// Telegram accepts for one.
const maxPhotoBytes = 5 << 20

// readPhoto returns the image file and its SHA-256.
func readPhoto(file string) ([]byte, string, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, "", err
	}
	switch {
	case len(data) > maxPhotoBytes:
		return nil, "", fmt.Errorf("%s is %d bytes; a group photo of more than %d MB is refused", file, len(data), maxPhotoBytes>>20)
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}), bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
	default:
		return nil, "", fmt.Errorf("%s is neither a JPEG nor a PNG image", file)
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]), nil
}

type permissionsModel struct {
	SendMessages types.Bool `tfsdk:"send_messages"`
	SendMedia    types.Bool `tfsdk:"send_media"`
	SendPolls    types.Bool `tfsdk:"send_polls"`
	EmbedLinks   types.Bool `tfsdk:"embed_links"`
	ChangeInfo   types.Bool `tfsdk:"change_info"`
	InviteUsers  types.Bool `tfsdk:"invite_users"`
	PinMessages  types.Bool `tfsdk:"pin_messages"`
	ManageTopics types.Bool `tfsdk:"manage_topics"`
}

var permissionsAttrTypes = map[string]attr.Type{
	"send_messages": types.BoolType, "send_media": types.BoolType, "send_polls": types.BoolType, "embed_links": types.BoolType,
	"change_info": types.BoolType, "invite_users": types.BoolType, "pin_messages": types.BoolType, "manage_topics": types.BoolType,
}

func permissionsObject(p tgclient.Permissions) types.Object {
	return types.ObjectValueMust(permissionsAttrTypes, map[string]attr.Value{
		"send_messages": types.BoolValue(p.SendMessages), "send_media": types.BoolValue(p.SendMedia),
		"send_polls": types.BoolValue(p.SendPolls), "embed_links": types.BoolValue(p.EmbedLinks),
		"change_info": types.BoolValue(p.ChangeInfo), "invite_users": types.BoolValue(p.InviteUsers),
		"pin_messages": types.BoolValue(p.PinMessages), "manage_topics": types.BoolValue(p.ManageTopics),
	})
}

// mergePermissions overlays the known values of the planned object on base.
func mergePermissions(ctx context.Context, base tgclient.Permissions, obj types.Object, diags *diag.Diagnostics) tgclient.Permissions {
	if obj.IsNull() || obj.IsUnknown() {
		return base
	}
	var pm permissionsModel
	diags.Append(obj.As(ctx, &pm, basetypes.ObjectAsOptions{})...)
	set := func(dst *bool, v types.Bool) {
		if !v.IsNull() && !v.IsUnknown() {
			*dst = v.ValueBool()
		}
	}
	set(&base.SendMessages, pm.SendMessages)
	set(&base.SendMedia, pm.SendMedia)
	set(&base.SendPolls, pm.SendPolls)
	set(&base.EmbedLinks, pm.EmbedLinks)
	set(&base.ChangeInfo, pm.ChangeInfo)
	set(&base.InviteUsers, pm.InviteUsers)
	set(&base.PinMessages, pm.PinMessages)
	set(&base.ManageTopics, pm.ManageTopics)
	return base
}

func (r *groupResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_group"
}

func permissionAttr(desc string) schema.BoolAttribute {
	return schema.BoolAttribute{
		Optional: true, Computed: true, MarkdownDescription: desc,
		PlanModifiers: []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
	}
}

func (r *groupResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A private Telegram **supergroup**, optionally with topics (forum mode).\n\n" +
			"The account the provider runs as creates the group and is its owner. " +
			"Destroying the resource deletes the group **and its whole history for every member**; that is refused while `deletion_protection` is `true` (the default).\n\n" +
			"Not managed: a public username, reactions, auto-delete timers, linked channels and join-to-send / join-request switches (those apply to public or linked groups only).",
		Attributes: map[string]schema.Attribute{
			"id": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "The supergroup's MTProto channel id. Use it as `group_id` in the other resources.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"chat_id": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "The same group as the Bot API knows it: `-100<id>`. This is the `chat_id` bots send to.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"title": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Group name.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 128)},
			},
			"description": schema.StringAttribute{
				Optional: true, Computed: true, Default: stringdefault.StaticString(""),
				MarkdownDescription: "The group's *about* text, shown in its profile. At most 255 characters.",
				Validators:          []validator.String{stringvalidator.LengthAtMost(255)},
			},
			"forum": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Topics (forum mode). Switching it off on a group that has topics merges their messages into one chat.",
			},
			"slow_mode_seconds": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(0),
				MarkdownDescription: "Minimum time between two messages of one member: `0` (off), `10`, `30`, `60`, `300`, `900` or `3600`.",
				Validators:          []validator.Int64{int64validator.OneOf(0, 10, 30, 60, 300, 900, 3600)},
			},
			"history_visible_to_new_members": schema.BoolAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "Whether people who join can read what was written before. Telegram does not allow changing this while the group is a forum (`FORUM_ENABLED`); leave it unset there.",
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.UseStateForUnknown()},
			},
			"protected_content": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Restrict saving content: no forwarding, copying or saving of messages.",
			},
			"permissions": schema.SingleNestedAttribute{
				Optional: true, Computed: true,
				MarkdownDescription: "What ordinary members may do (the group's default rights). A right left out keeps whatever the group has. Telegram has no per-topic rights: these apply to the whole group.",
				PlanModifiers:       []planmodifier.Object{objectplanmodifier.UseStateForUnknown()},
				Attributes: map[string]schema.Attribute{
					"send_messages": permissionAttr("Send text messages. When `false`, the three rights below must be `false` too."),
					"send_media":    permissionAttr("Send photos, videos, files, voice and video messages, music, stickers, GIFs, games and inline-bot results. Telegram has a separate switch for each; this sets them together."),
					"send_polls":    permissionAttr("Send polls."),
					"embed_links":   permissionAttr("Show link previews."),
					"change_info":   permissionAttr("Change the group's name, photo and description."),
					"invite_users":  permissionAttr("Add members."),
					"pin_messages":  permissionAttr("Pin messages."),
					"manage_topics": permissionAttr("Create topics (forum groups)."),
				},
			},
			"photo": schema.StringAttribute{
				Optional: true,
				MarkdownDescription: "Path to the group's photo: a JPEG or PNG file, square, 640×640 or larger (Telegram crops it to a circle). " +
					"The file is uploaded when its contents change, and again when somebody changes the photo in Telegram. " +
					"Left unset, the photo is not managed; removing the attribute keeps the photo the group has.",
				Validators: []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"photo_sha256": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "SHA-256 of the file last uploaded from `photo`; empty when the photo is not managed or was changed outside Terraform.",
			},
			"photo_id": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "Telegram's id of the group's current photo; `0` when it has none.",
			},
			"deletion_protection": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				MarkdownDescription: "While `true`, `terraform destroy` (or removing the resource) fails instead of deleting the group. Set it to `false` and apply before destroying.",
			},
		},
	}
}

func (r *groupResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *groupResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg groupModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.Permissions.IsNull() || cfg.Permissions.IsUnknown() {
		return
	}
	var pm permissionsModel
	resp.Diagnostics.Append(cfg.Permissions.As(ctx, &pm, basetypes.ObjectAsOptions{})...)
	if pm.SendMessages.IsNull() || pm.SendMessages.IsUnknown() || pm.SendMessages.ValueBool() {
		return
	}
	for name, v := range map[string]types.Bool{"send_media": pm.SendMedia, "send_polls": pm.SendPolls, "embed_links": pm.EmbedLinks} {
		if !v.IsUnknown() && (v.IsNull() || v.ValueBool()) {
			resp.Diagnostics.AddAttributeError(path.Root("permissions").AtName(name), "Conflicting permissions",
				fmt.Sprintf("send_messages is false, which stops members from posting anything; set %s = false as well so the configuration says what Telegram will do.", name))
		}
	}
}

// ModifyPlan decides whether the photo has to be uploaded: when the file's
// contents differ from what was uploaded last (Read clears that record when
// the photo was changed in Telegram).
func (r *groupResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.Plan.Raw.IsNull() {
		return // destroy
	}
	var plan groupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var state *groupModel
	if !req.State.Raw.IsNull() {
		state = &groupModel{}
		resp.Diagnostics.Append(req.State.Get(ctx, state)...)
		if resp.Diagnostics.HasError() {
			return
		}
	}
	sha, id := types.StringValue(""), types.Int64Unknown()
	if state != nil && !state.PhotoID.IsNull() {
		id = state.PhotoID
	}
	switch {
	case plan.Photo.IsUnknown():
		sha, id = types.StringUnknown(), types.Int64Unknown()
	case !plan.Photo.IsNull():
		_, sum, err := readPhoto(plan.Photo.ValueString())
		if err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("photo"), "Could not read the group photo", err.Error())
			return
		}
		sha = types.StringValue(sum)
		if state == nil || state.PhotoSHA256.ValueString() != sum {
			id = types.Int64Unknown()
		}
	}
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("photo_sha256"), sha)...)
	resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("photo_id"), id)...)
}

// uploadPhoto sends the planned photo file. It reads the file again and
// refuses one that changed since the plan, so what is applied is what was
// reviewed.
func (r *groupResource) uploadPhoto(ctx context.Context, groupID int64, plan groupModel) error {
	data, sum, err := readPhoto(plan.Photo.ValueString())
	if err != nil {
		return err
	}
	if want := plan.PhotoSHA256.ValueString(); !plan.PhotoSHA256.IsUnknown() && want != sum {
		return fmt.Errorf("%s changed after the plan was made (planned %s, now %s): plan again", plan.Photo.ValueString(), want[:12], sum[:12])
	}
	return r.backend.SetGroupPhoto(ctx, groupID, data)
}

// model builds the state. photo carries the photo attributes to keep: the
// path and the hash of what was uploaded last.
func (r *groupResource) model(g tgclient.Group, deletionProtection types.Bool, photo groupModel) groupModel {
	if deletionProtection.IsNull() || deletionProtection.IsUnknown() {
		deletionProtection = types.BoolValue(true)
	}
	sha := photo.PhotoSHA256
	if photo.Photo.IsNull() || sha.IsNull() || sha.IsUnknown() {
		sha = types.StringValue("")
	}
	return groupModel{
		Photo:              photo.Photo,
		PhotoSHA256:        sha,
		PhotoID:            types.Int64Value(g.PhotoID),
		ID:                 types.Int64Value(g.ID),
		ChatID:             types.Int64Value(tgclient.ChatID(g.ID)),
		Title:              types.StringValue(g.Title),
		Description:        types.StringValue(g.Description),
		Forum:              types.BoolValue(g.Forum),
		SlowModeSeconds:    types.Int64Value(int64(g.SlowModeSeconds)),
		HistoryVisible:     types.BoolValue(!g.HistoryHidden),
		ProtectedContent:   types.BoolValue(g.ProtectedContent),
		Permissions:        permissionsObject(g.Permissions),
		DeletionProtection: deletionProtection,
	}
}

// diff builds the update that takes the group from current to plan.
func (r *groupResource) diff(ctx context.Context, current tgclient.Group, plan groupModel, diags *diag.Diagnostics) (tgclient.GroupUpdate, bool) {
	var u tgclient.GroupUpdate
	changed := false
	if v := plan.Title.ValueString(); !plan.Title.IsUnknown() && v != current.Title {
		u.Title, changed = &v, true
	}
	if v := plan.Description.ValueString(); !plan.Description.IsUnknown() && v != current.Description {
		u.Description, changed = &v, true
	}
	if v := plan.Forum.ValueBool(); !plan.Forum.IsUnknown() && v != current.Forum {
		u.Forum, changed = &v, true
	}
	if v := int(plan.SlowModeSeconds.ValueInt64()); !plan.SlowModeSeconds.IsUnknown() && v != current.SlowModeSeconds {
		u.SlowModeSeconds, changed = &v, true
	}
	if !plan.HistoryVisible.IsUnknown() && !plan.HistoryVisible.IsNull() {
		if hidden := !plan.HistoryVisible.ValueBool(); hidden != current.HistoryHidden {
			u.HistoryHidden, changed = &hidden, true
		}
	}
	if v := plan.ProtectedContent.ValueBool(); !plan.ProtectedContent.IsUnknown() && v != current.ProtectedContent {
		u.ProtectedContent, changed = &v, true
	}
	if want := mergePermissions(ctx, current.Permissions, plan.Permissions, diags); want != current.Permissions {
		u.Permissions, changed = &want, true
	}
	return u, changed
}

func (r *groupResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan groupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	g, err := r.backend.CreateGroup(ctx, plan.Title.ValueString(), plan.Description.ValueString(), plan.Forum.ValueBool())
	if err != nil {
		addError(&resp.Diagnostics, "Could not create the group", err)
		return
	}
	// The group exists from here on. If a setting cannot be applied, take the
	// (still empty) group away again rather than leave a half-configured one
	// that Terraform would want to replace.
	rollback := func(summary string, cause error) {
		detail := cause.Error()
		if delErr := r.backend.DeleteGroup(ctx, g.ID); delErr != nil {
			detail += fmt.Sprintf("\n\nThe new group %d (%q) could not be removed again: %s. Delete it in Telegram, or import it with `terraform import <address> %d`.", g.ID, g.Title, delErr, g.ID)
		} else {
			detail += "\n\nThe group that had just been created was removed again; nothing was left behind."
		}
		resp.Diagnostics.AddError(summary, detail)
	}
	if u, changed := r.diff(ctx, g, plan, &resp.Diagnostics); changed && !resp.Diagnostics.HasError() {
		if err := r.backend.UpdateGroup(ctx, g.ID, u); err != nil {
			rollback("Could not apply the group's settings", err)
			return
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !plan.Photo.IsNull() {
		if err := r.uploadPhoto(ctx, g.ID, plan); err != nil {
			rollback("Could not set the group photo", err)
			return
		}
	}
	g, err = r.backend.GetGroup(ctx, g.ID)
	if err != nil {
		rollback("Could not read the new group back", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(g, plan.DeletionProtection, plan))...)
}

func (r *groupResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state groupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	g, err := r.backend.GetGroup(ctx, state.ID.ValueInt64())
	if notFound(err) {
		resp.Diagnostics.AddWarning("Group no longer exists",
			fmt.Sprintf("Group %d (%q) was deleted, or the account is no longer in it. It is removed from state and will be planned for creation.", state.ID.ValueInt64(), state.Title.ValueString()))
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the group", err)
		return
	}
	if !state.PhotoID.IsNull() && state.PhotoID.ValueInt64() != g.PhotoID {
		// Somebody changed or removed the photo: forget what was uploaded, so
		// that the next plan puts the configured file back.
		state.PhotoSHA256 = types.StringValue("")
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(g, state.DeletionProtection, state))...)
}

func (r *groupResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state groupModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := state.ID.ValueInt64()
	current, err := r.backend.GetGroup(ctx, id)
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the group", err)
		return
	}
	u, changed := r.diff(ctx, current, plan, &resp.Diagnostics)
	if resp.Diagnostics.HasError() {
		return
	}
	if changed {
		if err := r.backend.UpdateGroup(ctx, id, u); err != nil {
			addError(&resp.Diagnostics, "Could not update the group", err)
			// Some of the changes may have been applied: record what is true now.
			if g, readErr := r.backend.GetGroup(ctx, id); readErr == nil {
				resp.Diagnostics.Append(resp.State.Set(ctx, r.model(g, state.DeletionProtection, state))...)
			}
			return
		}
	}
	photo := plan
	if !plan.Photo.IsNull() && plan.PhotoSHA256.ValueString() != state.PhotoSHA256.ValueString() {
		if err := r.uploadPhoto(ctx, id, plan); err != nil {
			addError(&resp.Diagnostics, "Could not set the group photo", err)
			// The other changes were applied; the photo is as it was.
			photo = state
		}
	}
	g, err := r.backend.GetGroup(ctx, id)
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the group", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(g, plan.DeletionProtection, photo))...)
}

func (r *groupResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state groupModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.DeletionProtection.IsNull() || state.DeletionProtection.ValueBool() {
		resp.Diagnostics.AddError("The group is protected from deletion",
			fmt.Sprintf("Deleting group %d (%q) erases its whole history for every member and cannot be undone, so it is refused while deletion_protection is true.\n\n"+
				"To delete it: set deletion_protection = false, apply, then destroy.\nTo stop managing it and keep the group: terraform state rm <address>.",
				state.ID.ValueInt64(), state.Title.ValueString()))
		return
	}
	if err := r.backend.DeleteGroup(ctx, state.ID.ValueInt64()); err != nil {
		addError(&resp.Diagnostics, "Could not delete the group", err)
	}
}

func (r *groupResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	n, err := strconv.ParseInt(strings.TrimSpace(req.ID), 10, 64)
	if err == nil {
		n, err = tgclient.NormalizeGroupID(n)
	}
	if err != nil {
		resp.Diagnostics.AddError("Invalid import id", "Import a group by its id: the channel id (e.g. 2234567890) or the Bot API chat id (e.g. -1002234567890). "+fmt.Sprint(err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), n)...)
}
