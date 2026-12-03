package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/babakhanov/terraform-provider-telegram/internal/tgclient"
)

// ---- telegram_group --------------------------------------------------------

type groupDataSource struct{ backend tgclient.Backend }

func newGroupDataSource() datasource.DataSource { return &groupDataSource{} }

type groupDataModel struct {
	ID               types.Int64  `tfsdk:"id"`
	ChatID           types.Int64  `tfsdk:"chat_id"`
	Title            types.String `tfsdk:"title"`
	Description      types.String `tfsdk:"description"`
	Forum            types.Bool   `tfsdk:"forum"`
	SlowModeSeconds  types.Int64  `tfsdk:"slow_mode_seconds"`
	HistoryVisible   types.Bool   `tfsdk:"history_visible_to_new_members"`
	ProtectedContent types.Bool   `tfsdk:"protected_content"`
	Permissions      types.Object `tfsdk:"permissions"`
	MemberCount      types.Int64  `tfsdk:"member_count"`
}

func (d *groupDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_group"
}

func (d *groupDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	perm := func(desc string) schema.BoolAttribute {
		return schema.BoolAttribute{Computed: true, MarkdownDescription: desc}
	}
	resp.Schema = schema.Schema{
		MarkdownDescription: "An existing supergroup the account is a member of, found by `id` or by exact `title`. Use it to find the id of a group you want to import, or to attach topics and members to a group managed elsewhere.",
		Attributes: map[string]schema.Attribute{
			"id":                             schema.Int64Attribute{Optional: true, Computed: true, MarkdownDescription: "Channel id, or the Bot API chat id (`-100…`). Exactly one of `id` and `title` is required."},
			"title":                          schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "Exact title. It is an error when no group, or more than one, has it."},
			"chat_id":                        schema.Int64Attribute{Computed: true, MarkdownDescription: "Bot API chat id (`-100<id>`)."},
			"description":                    schema.StringAttribute{Computed: true, MarkdownDescription: "The group's *about* text."},
			"forum":                          schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether topics are enabled."},
			"slow_mode_seconds":              schema.Int64Attribute{Computed: true, MarkdownDescription: "Slow mode interval, `0` = off."},
			"history_visible_to_new_members": schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether new members can read earlier messages."},
			"protected_content":              schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether forwarding and saving are restricted."},
			"member_count":                   schema.Int64Attribute{Computed: true, MarkdownDescription: "Number of members."},
			"permissions": schema.SingleNestedAttribute{
				Computed: true, MarkdownDescription: "What ordinary members may do.",
				Attributes: map[string]schema.Attribute{
					"send_messages": perm("Send text messages."), "send_media": perm("Send media of every kind."), "send_polls": perm("Send polls."),
					"embed_links": perm("Show link previews."), "change_info": perm("Change the group's info."), "invite_users": perm("Add members."),
					"pin_messages": perm("Pin messages."), "manage_topics": perm("Create topics."),
				},
			},
		},
	}
}

func (d *groupDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *groupDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg groupDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	byID, byTitle := !cfg.ID.IsNull(), !cfg.Title.IsNull()
	if byID == byTitle {
		resp.Diagnostics.AddError("Exactly one of id and title is required", "Give the group's id, or its exact title.")
		return
	}
	var g tgclient.Group
	if byID {
		var err error
		if g, err = d.backend.GetGroup(ctx, cfg.ID.ValueInt64()); err != nil {
			addError(&resp.Diagnostics, "Could not find the group", err)
			return
		}
	} else {
		groups, err := d.backend.FindGroups(ctx, cfg.Title.ValueString())
		if err != nil {
			addError(&resp.Diagnostics, "Could not list the account's groups", err)
			return
		}
		switch len(groups) {
		case 0:
			resp.Diagnostics.AddAttributeError(path.Root("title"), "No such group",
				fmt.Sprintf("The account is in no supergroup titled %q. Basic groups (not yet upgraded to supergroups) and channels are not listed.", cfg.Title.ValueString()))
			return
		case 1:
			g = groups[0]
		default:
			ids := make([]int64, len(groups))
			for i, x := range groups {
				ids[i] = x.ID
			}
			resp.Diagnostics.AddAttributeError(path.Root("title"), "More than one group has this title",
				fmt.Sprintf("%d supergroups are titled %q (ids %v). Select one by id.", len(groups), cfg.Title.ValueString(), ids))
			return
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, groupDataModel{
		ID: types.Int64Value(g.ID), ChatID: types.Int64Value(tgclient.ChatID(g.ID)), Title: types.StringValue(g.Title),
		Description: types.StringValue(g.Description), Forum: types.BoolValue(g.Forum),
		SlowModeSeconds: types.Int64Value(int64(g.SlowModeSeconds)), HistoryVisible: types.BoolValue(!g.HistoryHidden),
		ProtectedContent: types.BoolValue(g.ProtectedContent), Permissions: permissionsObject(g.Permissions),
		MemberCount: types.Int64Value(int64(g.MemberCount)),
	})...)
}

// ---- telegram_topic and telegram_topics ------------------------------------

var topicAttrTypes = map[string]attr.Type{
	"topic_id": types.Int64Type, "title": types.StringType, "general": types.BoolType, "closed": types.BoolType,
	"hidden": types.BoolType, "icon_color": types.Int64Type, "icon_emoji_id": types.Int64Type,
}

func topicObject(t tgclient.Topic) attr.Value {
	return types.ObjectValueMust(topicAttrTypes, map[string]attr.Value{
		"topic_id": types.Int64Value(int64(t.ID)), "title": types.StringValue(t.Title), "general": types.BoolValue(t.ID == tgclient.GeneralTopicID),
		"closed": types.BoolValue(t.Closed), "hidden": types.BoolValue(t.Hidden),
		"icon_color": types.Int64Value(int64(t.IconColor)), "icon_emoji_id": types.Int64Value(t.IconEmojiID),
	})
}

func topicComputedAttributes() map[string]schema.Attribute {
	return map[string]schema.Attribute{
		"topic_id":      schema.Int64Attribute{Computed: true, MarkdownDescription: "The topic's id within the group (the Bot API's `message_thread_id`)."},
		"general":       schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether this is the built-in General topic."},
		"closed":        schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the topic is closed."},
		"hidden":        schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the topic is hidden (General only)."},
		"icon_color":    schema.Int64Attribute{Computed: true, MarkdownDescription: "Colour of the default icon (RGB)."},
		"icon_emoji_id": schema.Int64Attribute{Computed: true, MarkdownDescription: "Custom emoji icon, `0` = none."},
	}
}

type topicsDataSource struct{ backend tgclient.Backend }

func newTopicsDataSource() datasource.DataSource { return &topicsDataSource{} }

type topicsDataModel struct {
	GroupID types.Int64 `tfsdk:"group_id"`
	Topics  types.List  `tfsdk:"topics"`
}

func (d *topicsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_topics"
}

func (d *topicsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := topicComputedAttributes()
	attrs["title"] = schema.StringAttribute{Computed: true, MarkdownDescription: "Topic name."}
	resp.Schema = schema.Schema{
		MarkdownDescription: "Every topic of a forum supergroup, ordered by id. Handy for writing `import` blocks for the topics of an existing group.",
		Attributes: map[string]schema.Attribute{
			"group_id": schema.Int64Attribute{Required: true, MarkdownDescription: "The forum supergroup."},
			"topics": schema.ListNestedAttribute{
				Computed: true, MarkdownDescription: "The topics.",
				NestedObject: schema.NestedAttributeObject{Attributes: attrs},
			},
		},
	}
}

func (d *topicsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *topicsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg topicsDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	topics, err := d.backend.ListTopics(ctx, cfg.GroupID.ValueInt64())
	if err != nil {
		addError(&resp.Diagnostics, "Could not list the topics", err)
		return
	}
	values := make([]attr.Value, len(topics))
	for i, t := range topics {
		values[i] = topicObject(t)
	}
	list, diags := types.ListValue(types.ObjectType{AttrTypes: topicAttrTypes}, values)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, topicsDataModel{GroupID: cfg.GroupID, Topics: list})...)
}

type topicDataSource struct{ backend tgclient.Backend }

func newTopicDataSource() datasource.DataSource { return &topicDataSource{} }

type topicDataModel struct {
	GroupID     types.Int64  `tfsdk:"group_id"`
	Title       types.String `tfsdk:"title"`
	TopicID     types.Int64  `tfsdk:"topic_id"`
	General     types.Bool   `tfsdk:"general"`
	Closed      types.Bool   `tfsdk:"closed"`
	Hidden      types.Bool   `tfsdk:"hidden"`
	IconColor   types.Int64  `tfsdk:"icon_color"`
	IconEmojiID types.Int64  `tfsdk:"icon_emoji_id"`
}

func (d *topicDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_topic"
}

func (d *topicDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := topicComputedAttributes()
	attrs["group_id"] = schema.Int64Attribute{Required: true, MarkdownDescription: "The forum supergroup."}
	attrs["title"] = schema.StringAttribute{Required: true, MarkdownDescription: "Exact topic name. It is an error when no topic, or more than one, has it."}
	resp.Schema = schema.Schema{
		MarkdownDescription: "One topic of a forum supergroup, found by exact title.",
		Attributes:          attrs,
	}
}

func (d *topicDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *topicDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg topicDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	topics, err := d.backend.ListTopics(ctx, cfg.GroupID.ValueInt64())
	if err != nil {
		addError(&resp.Diagnostics, "Could not list the topics", err)
		return
	}
	var found []tgclient.Topic
	for _, t := range topics {
		if t.Title == cfg.Title.ValueString() {
			found = append(found, t)
		}
	}
	if len(found) != 1 {
		resp.Diagnostics.AddAttributeError(path.Root("title"), "Topic not found exactly once",
			fmt.Sprintf("%d topics of group %d are titled %q; expected exactly one.", len(found), cfg.GroupID.ValueInt64(), cfg.Title.ValueString()))
		return
	}
	t := found[0]
	resp.Diagnostics.Append(resp.State.Set(ctx, topicDataModel{
		GroupID: cfg.GroupID, Title: cfg.Title, TopicID: types.Int64Value(int64(t.ID)), General: types.BoolValue(t.ID == tgclient.GeneralTopicID),
		Closed: types.BoolValue(t.Closed), Hidden: types.BoolValue(t.Hidden),
		IconColor: types.Int64Value(int64(t.IconColor)), IconEmojiID: types.Int64Value(t.IconEmojiID),
	})...)
}

// ---- telegram_user ---------------------------------------------------------

type userDataSource struct{ backend tgclient.Backend }

func newUserDataSource() datasource.DataSource { return &userDataSource{} }

type userDataModel struct {
	ID       types.Int64  `tfsdk:"id"`
	Username types.String `tfsdk:"username"`
	Phone    types.String `tfsdk:"phone"`
	Bot      types.Bool   `tfsdk:"bot"`
}

func (d *userDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_user"
}

func (d *userDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Looks up a Telegram user or bot and returns its id — what `telegram_member` and `telegram_admin` take. With neither `username` nor `phone`, it returns the account the provider runs as.\n\n" +
			"Prefer usernames. A lookup by phone number works only when that person lets this account find them by number, and it puts the number into Terraform state. " +
			"Names and other profile data are deliberately not exposed, to keep personal data out of state.",
		Attributes: map[string]schema.Attribute{
			"username": schema.StringAttribute{Optional: true, Computed: true, MarkdownDescription: "Username, with or without `@`. Usernames can change hands: the id is what identifies the account."},
			"phone":    schema.StringAttribute{Optional: true, Sensitive: true, MarkdownDescription: "Phone number in international format. Stored in state."},
			"id":       schema.Int64Attribute{Computed: true, MarkdownDescription: "The user's Telegram id."},
			"bot":      schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the account is a bot."},
		},
	}
}

func (d *userDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *userDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg userDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if !cfg.Username.IsNull() && !cfg.Phone.IsNull() {
		resp.Diagnostics.AddError("username and phone are mutually exclusive", "Look the user up by one of them.")
		return
	}
	u, err := d.backend.ResolveUser(ctx, tgclient.UserQuery{Username: cfg.Username.ValueString(), Phone: cfg.Phone.ValueString()})
	if err != nil {
		summary := "Could not find the user"
		if notFound(err) && !cfg.Username.IsNull() {
			summary = fmt.Sprintf("Nobody has the username %q", cfg.Username.ValueString())
		}
		addError(&resp.Diagnostics, summary, err)
		return
	}
	username := cfg.Username
	if username.IsNull() {
		username = types.StringValue(u.Username)
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, userDataModel{
		ID: types.Int64Value(u.ID), Username: username, Phone: cfg.Phone, Bot: types.BoolValue(u.Bot),
	})...)
}

// ---- telegram_group_members ------------------------------------------------

type groupMembersDataSource struct{ backend tgclient.Backend }

func newGroupMembersDataSource() datasource.DataSource { return &groupMembersDataSource{} }

type groupMembersDataModel struct {
	GroupID types.Int64 `tfsdk:"group_id"`
	Members types.List  `tfsdk:"members"`
}

var groupMemberAttrTypes = map[string]attr.Type{
	"user_id": types.Int64Type, "username": types.StringType, "bot": types.BoolType, "status": types.StringType,
}

func (d *groupMembersDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_group_members"
}

func (d *groupMembersDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "Everyone who is in a supergroup right now, bots included — to compare with the members the configuration declares, " +
			"for example in a `check` that reports people who joined through an invite link.\n\n" +
			"The account must be allowed to see the member list (an administrator always is). " +
			"Names and other profile data are deliberately not exposed, to keep personal data out of state; " +
			"a member without a username has an empty `username`.",
		Attributes: map[string]schema.Attribute{
			"group_id": schema.Int64Attribute{Required: true, MarkdownDescription: "The group: `telegram_group.<name>.id`, or a Bot API chat id (`-100…`)."},
			"members": schema.ListNestedAttribute{
				Computed:            true,
				MarkdownDescription: "The members, ordered by user id.",
				NestedObject: schema.NestedAttributeObject{Attributes: map[string]schema.Attribute{
					"user_id":  schema.Int64Attribute{Computed: true, MarkdownDescription: "The user's Telegram id."},
					"username": schema.StringAttribute{Computed: true, MarkdownDescription: "Username without `@`; empty when the user has none."},
					"bot":      schema.BoolAttribute{Computed: true, MarkdownDescription: "Whether the account is a bot."},
					"status":   schema.StringAttribute{Computed: true, MarkdownDescription: "`creator`, `administrator`, `member` or `restricted`."},
				}},
			},
		},
	}
}

func (d *groupMembersDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *groupMembersDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var cfg groupMembersDataModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	members, err := d.backend.ListMembers(ctx, cfg.GroupID.ValueInt64())
	if err != nil {
		addError(&resp.Diagnostics, "Could not list the group's members", err)
		return
	}
	objType := types.ObjectType{AttrTypes: groupMemberAttrTypes}
	values := make([]attr.Value, 0, len(members))
	for _, m := range members {
		values = append(values, types.ObjectValueMust(groupMemberAttrTypes, map[string]attr.Value{
			"user_id": types.Int64Value(m.User.ID), "username": types.StringValue(m.User.Username),
			"bot": types.BoolValue(m.User.Bot), "status": types.StringValue(m.Status),
		}))
	}
	list, diags := types.ListValue(objType, values)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, groupMembersDataModel{GroupID: cfg.GroupID, Members: list})...)
}

// ---- telegram_topic_icons --------------------------------------------------

type topicIconsDataSource struct{ backend tgclient.Backend }

func newTopicIconsDataSource() datasource.DataSource { return &topicIconsDataSource{} }

type topicIconsDataModel struct {
	Icons types.Map `tfsdk:"icons"`
}

func (d *topicIconsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_topic_icons"
}

func (d *topicIconsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		MarkdownDescription: "The emoji Telegram offers as topic icons to every account, as a map from the emoji to the id `telegram_topic.icon_emoji_id` takes: " +
			"`icon_emoji_id = data.telegram_topic_icons.all.icons[\"🚀\"]`.\n\n" +
			"The set is Telegram's and it is small (a few dozen pictograms); an emoji that is not in it has no entry. Other custom emoji work as topic icons only for Telegram Premium accounts.",
		Attributes: map[string]schema.Attribute{
			"icons": schema.MapAttribute{
				Computed: true, ElementType: types.Int64Type,
				MarkdownDescription: "Emoji → custom emoji id. Keys carry no variation selector (U+FE0F): look an emoji up with `replace(emoji, \"\\ufe0f\", \"\")`. Where the set has several pictograms for one emoji, the first is listed.",
			},
		},
	}
}

func (d *topicIconsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.backend = backendFrom(req.ProviderData, &resp.Diagnostics)
}

func (d *topicIconsDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	icons, err := d.backend.TopicIcons(ctx)
	if err != nil {
		addError(&resp.Diagnostics, "Could not read the topic icons", err)
		return
	}
	values := map[string]attr.Value{}
	for _, i := range icons {
		// "⚡" and "⚡️" are one emoji with and without the invisible
		// variation selector: keys never carry it.
		key := strings.ReplaceAll(i.Emoji, "\ufe0f", "")
		if _, ok := values[key]; !ok {
			values[key] = types.Int64Value(i.ID)
		}
	}
	m, diags := types.MapValue(types.Int64Type, values)
	resp.Diagnostics.Append(diags...)
	resp.Diagnostics.Append(resp.State.Set(ctx, topicIconsDataModel{Icons: m})...)
}
