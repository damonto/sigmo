import SwiftUI

struct NotificationSettingsView: View {
    @Bindable var state: SettingsState
    @State private var editor: ChannelEditor?
    @State private var deleteTarget: NotificationChannelOption?
    @State private var pendingChange: ChannelChange?

    private var busy: Bool { state.busy || pendingChange != nil }

    var body: some View {
        SettingsAccessView(session: state.session) {
            Form {
                if state.snapshot != nil {
                    let channels = state.configuredChannels
                    Section("settings.businessChannels") {
                        if channels.isEmpty {
                            Text("settings.channelsEmpty").foregroundStyle(.secondary)
                        }
                        ForEach(channels) { channel in
                            channelRow(channel)
                        }
                    }
                    let availableChannels = channels.filter(\.enabled)
                    Section {
                        if availableChannels.isEmpty {
                            Text("settings.noEnabledNotificationChannels").foregroundStyle(.secondary)
                        }
                        ForEach(availableChannels) { channel in
                            Toggle(isOn: Binding(
                                get: { state.notificationDestinations.contains(channel.id) },
                                set: { pendingChange = .destination(channel.id, $0) }
                            )) {
                                Text(channel.name)
                            }
                            .accessibilityIdentifier("notification-destination-\(channel.id)")
                        }
                    } header: {
                        Text("settings.businessChannelRouting")
                    } footer: {
                        Text("settings.businessChannelsDescription")
                    }
                } else if state.busy {
                    ProgressView()
                }
            }
            .disabled(busy)
            .detailErrorAlert(editor == nil ? state.failure : nil)
            .refreshable { await state.load(force: true) }
            .foregroundTask { await state.load() }
            .sheet(item: $editor, onDismiss: state.clearFailure) { editor in
                NotificationChannelEditorView(state: state, channel: editor.channel)
            }
            .confirmationDialog(
                "settings.deleteChannel",
                isPresented: Binding(get: { deleteTarget != nil }, set: { if !$0 { deleteTarget = nil } }),
                titleVisibility: .visible,
                presenting: deleteTarget
            ) { channel in
                Button("settings.deleteChannel", role: .destructive) { pendingChange = .delete(channel.id) }
                    .accessibilityIdentifier("confirm-delete-channel")
            } message: { channel in
                Text(String(format: settingsText("settings.deleteChannelDescription"), channel.name))
            }
            .task(id: pendingChange) {
                guard let pendingChange else { return }
                switch pendingChange {
                case let .enabled(id, enabled): await state.setChannelEnabled(id, enabled: enabled)
                case let .destination(id, selected): await state.setNotificationDestination(id, selected: selected)
                case let .delete(id): await state.deleteChannel(id)
                }
                if !Task.isCancelled { self.pendingChange = nil }
            }
            .onDisappear { pendingChange = nil }
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button {
                        state.clearFailure()
                        editor = ChannelEditor()
                    } label: {
                        Image(systemName: "plus")
                    }
                    .accessibilityLabel(Text("settings.addChannel"))
                    .accessibilityIdentifier("add-notification-channel")
                    .disabled(busy || state.channelSchemas.isEmpty)
                }
            }
        }
        .navigationTitle("settings.notificationTitle").navigationBarTitleDisplayMode(.inline)
    }

    private func channelRow(_ channel: NotificationChannelOption) -> some View {
        Toggle(isOn: Binding(
            get: { channel.enabled },
            set: { pendingChange = .enabled(channel.id, $0) }
        )) {
            VStack(alignment: .leading, spacing: 2) {
                Text(channel.name)
                Text(settingsText(channel.typeLabel))
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .accessibilityLabel(Text(String(format: settingsText("settings.channelEnableAction"), channel.name)))
        .accessibilityIdentifier("channel-enabled-\(channel.id)")
        .swipeActions(edge: .trailing, allowsFullSwipe: false) {
            // Leave the row in place until the user confirms and deletion succeeds.
            Button {
                deleteTarget = channel
            } label: {
                Image(systemName: "trash")
            }
            .tint(.red)
            .accessibilityLabel(Text("settings.deleteChannel"))
            .accessibilityIdentifier("delete-channel-\(channel.id)")
            Button {
                editChannel(channel)
            } label: {
                Image(systemName: "pencil")
            }
            .tint(.blue)
            .accessibilityLabel(Text("settings.editChannel"))
            .accessibilityIdentifier("edit-channel-\(channel.id)")
        }
        .contextMenu {
            Button("settings.editChannel", systemImage: "pencil") { editChannel(channel) }
            Button("settings.deleteChannel", systemImage: "trash", role: .destructive) {
                deleteTarget = channel
            }
        }
    }

    private func editChannel(_ channel: NotificationChannelOption) {
        state.clearFailure()
        editor = ChannelEditor(channel: channel)
    }

    private struct ChannelEditor: Identifiable {
        let id = UUID()
        var channel: NotificationChannelOption?
    }

    private enum ChannelChange: Equatable {
        case enabled(String, Bool)
        case destination(String, Bool)
        case delete(String)
    }
}

private struct NotificationChannelEditorView: View {
    @Environment(\.dismiss) private var dismiss
    let state: SettingsState
    let channel: NotificationChannelOption?
    @State private var type = ""
    @State private var name = ""
    @State private var fields: SettingsFields = [:]

    private var schema: NotificationSchema? { state.channelSchemas.first { $0.key == type } }
    private var canSave: Bool {
        guard let schema, !state.busy, !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty else {
            return false
        }
        return state.validation(fields: schema.fields, values: fields) == nil
    }

    init(state: SettingsState, channel: NotificationChannelOption?) {
        self.state = state
        self.channel = channel
        if let channel {
            _type = State(initialValue: channel.type)
            _name = State(initialValue: channel.name)
            _fields = State(initialValue: state.channels[channel.id]?.filter {
                !["type", "name", "enabled"].contains($0.key)
            } ?? [:])
        }
    }

    var body: some View {
        NavigationStack {
            Form {
                if channel == nil {
                    Section {
                        Picker("settings.channelType", selection: Binding(get: { type }, set: chooseType)) {
                            Text("settings.chooseChannelType").tag("").disabled(true)
                            ForEach(state.channelSchemas) { schema in
                                Text(settingsText(schema.label)).tag(schema.key)
                            }
                        }
                        .pickerStyle(.menu)
                        .accessibilityIdentifier("notification-channel-type")
                    }
                }
                if let schema {
                    Section {
                        TextField("settings.channelName", text: $name)
                            .accessibilityIdentifier("notification-channel-name")
                    } header: {
                        if channel != nil { Text(settingsText(schema.label)) }
                    }
                    ForEach(schema.fields) { field in
                        SettingsFieldRow(field: field, value: Binding(
                            get: { fields[field.key] ?? .null },
                            set: { fields[field.key] = $0 }
                        ))
                    }
                    .id(schema.key)
                }
            }
            .disabled(state.busy)
            .navigationTitle(channel == nil ? Text("settings.addChannel") : Text("settings.editChannel"))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("common.cancel") { dismiss() }
                        .disabled(state.busy)
                        .accessibilityIdentifier("cancel-channel-editor")
                }
                ToolbarItem(placement: .confirmationAction) {
                    AsyncActionButton(title: "common.save", id: "save-settings", progressPlacement: .replacingLabel) {
                        if await state.saveChannel(id: channel?.id, type: type, name: name, fields: fields) {
                            dismiss()
                        }
                    }
                    .disabled(!canSave)
                }
            }
            .detailErrorAlert(state.failure)
        }
        .interactiveDismissDisabled(state.busy)
    }

    private func chooseType(_ key: String) {
        guard key != type, let schema = state.channelSchemas.first(where: { $0.key == key }) else { return }
        type = key
        fields = [:]
        let base = settingsText(schema.label)
        let existing = state.configuredChannels.filter { $0.type == key }
        var suffix = existing.count + 1
        name = suffix == 1 ? base : "\(base) \(suffix)"
        while existing.contains(where: { $0.name == name }) {
            suffix += 1
            name = "\(base) \(suffix)"
        }
    }
}
