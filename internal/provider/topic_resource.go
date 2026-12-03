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
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

var (
	_ resource.Resource                   = (*topicResource)(nil)
	_ resource.ResourceWithConfigure      = (*topicResource)(nil)
	_ resource.ResourceWithImportState    = (*topicResource)(nil)
	_ resource.ResourceWithValidateConfig = (*topicResource)(nil)
)

type topicResource struct{ backend tgclient.Backend }

func newTopicResource() resource.Resource { return &topicResource{} }

type topicModel struct {
	ID                     types.String `tfsdk:"id"`
	GroupID                types.Int64  `tfsdk:"group_id"`
	TopicID                types.Int64  `tfsdk:"topic_id"`
	General                types.Bool   `tfsdk:"general"`
	Title                  types.String `tfsdk:"title"`
	IconColor              types.Int64  `tfsdk:"icon_color"`
	IconEmojiID            types.Int64  `tfsdk:"icon_emoji_id"`
	Closed                 types.Bool   `tfsdk:"closed"`
	Hidden                 types.Bool   `tfsdk:"hidden"`
	DeleteHistoryOnDestroy types.Bool   `tfsdk:"delete_history_on_destroy"`
}

func (r *topicResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_topic"
}

func (r *topicResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "A topic of a forum supergroup.\n\n" +
			"Every forum has a built-in **General** topic (id 1) that cannot be created or deleted. Manage it with `general = true`: the resource then adopts it, and can rename, close or hide it.\n\n" +
			"Deleting a topic in Telegram deletes **every message in it**. Destroying this resource therefore only *closes* the topic and stops managing it, unless `delete_history_on_destroy = true`.\n\n" +
			"Telegram has no per-topic membership or permissions: whoever is in the group sees every topic. Closing a topic stops ordinary members from posting in it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:            true,
				MarkdownDescription: "`<group_id>/<topic_id>`.",
				PlanModifiers:       []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"group_id": groupIDAttribute(),
			"topic_id": schema.Int64Attribute{
				Computed:            true,
				MarkdownDescription: "The topic's id within the group. This is the Bot API's `message_thread_id`.",
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
			},
			"general": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Manage the built-in General topic instead of creating a topic.",
				PlanModifiers:       []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
			},
			"title": schema.StringAttribute{
				Required:            true,
				MarkdownDescription: "Topic name.",
				Validators:          []validator.String{stringvalidator.LengthBetween(1, 128)},
			},
			"icon_color": schema.Int64Attribute{
				Optional: true, Computed: true,
				MarkdownDescription: "Colour of the default icon, as RGB: `7322096` (blue), `16766590` (yellow), `13338331` (violet), `9367192` (green), `16749490` (rose) or `16478047` (red). Telegram picks one when unset and never lets it change afterwards, so changing it replaces the topic.",
				Validators:          []validator.Int64{int64validator.OneOf(0x6FB9F0, 0xFFD67E, 0xCB86DB, 0x8EEE98, 0xFF93B2, 0xFB6F5F)},
				PlanModifiers:       []planmodifier.Int64{int64planmodifier.UseStateForUnknown(), int64planmodifier.RequiresReplaceIfConfigured()},
			},
			"icon_emoji_id": schema.Int64Attribute{
				Optional: true, Computed: true, Default: int64default.StaticInt64(0),
				MarkdownDescription: "Custom emoji shown as the topic's icon (its document id); `0` = the coloured default icon. Not available for the General topic.",
			},
			"closed": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "A closed topic accepts messages only from administrators with the *manage topics* right. Use it for announcement-style topics.",
			},
			"hidden": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "Hide the topic from the list. Telegram allows this for the General topic only.",
			},
			"delete_history_on_destroy": schema.BoolAttribute{
				Optional: true, Computed: true, Default: booldefault.StaticBool(false),
				MarkdownDescription: "On destroy, delete the topic together with all of its messages. Default `false`: the topic is closed and left in place.",
			},
		},
	}
}

func (r *topicResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (r *topicResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var cfg topicModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || cfg.General.IsUnknown() {
		return
	}
	general := cfg.General.ValueBool()
	if !general && cfg.Hidden.ValueBool() {
		resp.Diagnostics.AddAttributeError(path.Root("hidden"), "Only the General topic can be hidden",
			"Telegram hides the General topic only. To take another topic out of use, close it.")
	}
	if general {
		if !cfg.IconColor.IsNull() || (!cfg.IconEmojiID.IsNull() && !cfg.IconEmojiID.IsUnknown() && cfg.IconEmojiID.ValueInt64() != 0) {
			resp.Diagnostics.AddAttributeError(path.Root("general"), "The General topic has a fixed icon",
				"icon_color and icon_emoji_id cannot be set together with general = true.")
		}
		if cfg.DeleteHistoryOnDestroy.ValueBool() {
			resp.Diagnostics.AddAttributeError(path.Root("delete_history_on_destroy"), "The General topic cannot be deleted",
				"Telegram does not allow deleting the General topic; hide it instead (hidden = true).")
		}
	}
}

func (r *topicResource) model(groupID int64, t tgclient.Topic, prev topicModel) topicModel {
	del := prev.DeleteHistoryOnDestroy
	if del.IsNull() || del.IsUnknown() {
		del = types.BoolValue(false)
	}
	return topicModel{
		ID:                     types.StringValue(joinID(groupID, t.ID)),
		GroupID:                types.Int64Value(groupID),
		TopicID:                types.Int64Value(int64(t.ID)),
		General:                types.BoolValue(t.ID == tgclient.GeneralTopicID),
		Title:                  types.StringValue(t.Title),
		IconColor:              types.Int64Value(int64(t.IconColor)),
		IconEmojiID:            types.Int64Value(t.IconEmojiID),
		Closed:                 types.BoolValue(t.Closed),
		Hidden:                 types.BoolValue(t.Hidden),
		DeleteHistoryOnDestroy: del,
	}
}

func topicDiff(current tgclient.Topic, plan topicModel) (tgclient.TopicUpdate, bool) {
	var u tgclient.TopicUpdate
	changed := false
	if v := plan.Title.ValueString(); v != current.Title {
		u.Title, changed = &v, true
	}
	if v := plan.IconEmojiID.ValueInt64(); !plan.IconEmojiID.IsUnknown() && v != current.IconEmojiID {
		u.IconEmojiID, changed = &v, true
	}
	if v := plan.Hidden.ValueBool(); !plan.Hidden.IsUnknown() && v != current.Hidden {
		u.Hidden, changed = &v, true
	}
	if v := plan.Closed.ValueBool(); !plan.Closed.IsUnknown() && v != current.Closed {
		u.Closed, changed = &v, true
	}
	return u, changed
}

func (r *topicResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan topicModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, err := tgclient.NormalizeGroupID(plan.GroupID.ValueInt64())
	if err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("group_id"), "Invalid group id", err.Error())
		return
	}

	var topic tgclient.Topic
	if plan.General.ValueBool() {
		topic, err = r.backend.GetTopic(ctx, groupID, tgclient.GeneralTopicID)
		if err != nil {
			addError(&resp.Diagnostics, "Could not find the General topic", fmt.Errorf("%w — is the group a forum (forum = true)?", err))
			return
		}
	} else {
		topic, err = r.backend.CreateTopic(ctx, groupID, plan.Title.ValueString(), int(plan.IconColor.ValueInt64()), plan.IconEmojiID.ValueInt64())
		if err != nil {
			addError(&resp.Diagnostics, "Could not create the topic", err)
			return
		}
	}
	// The topic exists: record it before anything else can fail.
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(groupID, topic, plan))...)

	if u, changed := topicDiff(topic, plan); changed {
		if err := r.backend.UpdateTopic(ctx, groupID, topic.ID, u); err != nil {
			addError(&resp.Diagnostics, "The topic exists, but its settings could not be applied", err)
			return
		}
		topic, err = r.backend.GetTopic(ctx, groupID, topic.ID)
		if err != nil {
			addError(&resp.Diagnostics, "Could not read the topic back", err)
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(groupID, topic, plan))...)
}

func (r *topicResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state topicModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	topic, err := r.backend.GetTopic(ctx, state.GroupID.ValueInt64(), int(state.TopicID.ValueInt64()))
	if notFound(err) {
		resp.State.RemoveResource(ctx)
		return
	}
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the topic", err)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(state.GroupID.ValueInt64(), topic, state))...)
}

func (r *topicResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state topicModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, topicID := state.GroupID.ValueInt64(), int(state.TopicID.ValueInt64())
	current, err := r.backend.GetTopic(ctx, groupID, topicID)
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the topic", err)
		return
	}
	if u, changed := topicDiff(current, plan); changed {
		if err := r.backend.UpdateTopic(ctx, groupID, topicID, u); err != nil {
			addError(&resp.Diagnostics, "Could not update the topic", err)
			if t, readErr := r.backend.GetTopic(ctx, groupID, topicID); readErr == nil {
				resp.Diagnostics.Append(resp.State.Set(ctx, r.model(groupID, t, state))...)
			}
			return
		}
		if current, err = r.backend.GetTopic(ctx, groupID, topicID); err != nil {
			addError(&resp.Diagnostics, "Could not read the topic", err)
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, r.model(groupID, current, plan))...)
}

func (r *topicResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state topicModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	groupID, topicID := state.GroupID.ValueInt64(), int(state.TopicID.ValueInt64())
	title := state.Title.ValueString()

	if topicID == tgclient.GeneralTopicID {
		resp.Diagnostics.AddWarning("The General topic stays",
			"Telegram does not allow deleting the General topic. It is no longer managed and was left as it is.")
		return
	}
	if state.DeleteHistoryOnDestroy.ValueBool() {
		if err := r.backend.DeleteTopic(ctx, groupID, topicID); err != nil {
			addError(&resp.Diagnostics, "Could not delete the topic", err)
		}
		return
	}
	closed := true
	err := r.backend.UpdateTopic(ctx, groupID, topicID, tgclient.TopicUpdate{Closed: &closed})
	if err != nil && !notFound(err) {
		addError(&resp.Diagnostics, "Could not close the topic", err)
		return
	}
	resp.Diagnostics.AddWarning("Topic closed, not deleted",
		fmt.Sprintf("Topic %q (%d) keeps its messages: it was closed and is no longer managed. To delete a topic with its history, apply delete_history_on_destroy = true before destroying, or delete it in Telegram.", title, topicID))
}

func (r *topicResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	groupID, rest, err := splitID(req.ID)
	var topicID int64
	if err == nil {
		topicID, err = strconv.ParseInt(rest, 10, 32)
	}
	if err != nil || topicID < 1 {
		resp.Diagnostics.AddError("Invalid import id", fmt.Sprintf("Import a topic as <group_id>/<topic_id> (the General topic is <group_id>/1). %v", err))
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group_id"), groupID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("topic_id"), topicID)...)
}
