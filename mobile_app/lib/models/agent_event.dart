import 'dart:convert';

import '../features/avatar3d/models/avatar3d_state.dart';

/// Estados de la State Machine de Rive.
/// Cuando la PC está apagada, suspendida o sin red Tailscale, pasa a [sleeping].
enum CharacterState {
  idle,
  listening,
  thinking,
  speaking,
  sleeping;

  static CharacterState fromWire(String? raw) {
    switch (raw?.toLowerCase().trim()) {
      case 'listening':
        return CharacterState.listening;
      case 'thinking':
        return CharacterState.thinking;
      case 'speaking':
        return CharacterState.speaking;
      case 'sleeping':
        return CharacterState.sleeping;
      case 'idle':
      default:
        return CharacterState.idle;
    }
  }
}

enum AgentEventType {
  state,
  chunk,
  notify,
  error,
  agentStatus,
  permissionRequest,
  toolLog,
  toolLogs,
  processes,
  unknown,
}

/// Evento recibido desde el servidor Go sobre WebSocket.
class AgentEvent {
  final AgentEventType type;
  final CharacterState? state;
  final String title;
  final String text;
  final String toolStatus;
  final bool done;
  final String message;
  final String sessionId;
  final AgentActivity? activity;
  final List<ToolLogEntry> logs;
  final List<ProcEntry> processes;

  const AgentEvent({
    this.activity,
    this.logs = const [],
    this.processes = const [],
    required this.type,
    this.state,
    this.title = '',
    this.text = '',
    this.toolStatus = '',
    this.done = false,
    this.message = '',
    this.sessionId = '',
  });

  factory AgentEvent.fromJson(Map<String, dynamic> json) {
    final rawType = (json['type'] as String? ?? '').toLowerCase().trim();
    final sid = json['session_id'] as String? ?? '';
    switch (rawType) {
      case 'state':
        return AgentEvent(
          type: AgentEventType.state,
          state: CharacterState.fromWire(json['state'] as String?),
          sessionId: sid,
        );
      case 'chunk':
        return AgentEvent(
          type: AgentEventType.chunk,
          text: json['text'] as String? ?? '',
          toolStatus: json['tool_status'] as String? ?? '',
          done: json['done'] as bool? ?? false,
          sessionId: sid,
        );
      case 'notify':
        return AgentEvent(
          type: AgentEventType.notify,
          title: json['title'] as String? ?? 'HyprAgent',
          text: json['text'] as String? ?? '',
          done: true,
          sessionId: sid,
        );
      case 'agent_status':
        return AgentEvent(
          type: AgentEventType.agentStatus,
          activity: AgentActivity.fromJson(json),
          sessionId: sid,
        );
      // title = workspace, text = command/file, toolStatus = tool, message = request id.
      // done = true means the request was answered or expired elsewhere.
      case 'permission_request':
        return AgentEvent(
          type: AgentEventType.permissionRequest,
          title: json['title'] as String? ?? '',
          text: json['detail'] as String? ?? '',
          toolStatus: json['label'] as String? ?? '',
          message: json['message'] as String? ?? '',
          done: json['done'] as bool? ?? false,
        );
      case 'tool_log':
        final log = json['log'];
        return AgentEvent(
          type: AgentEventType.toolLog,
          logs: log is Map<String, dynamic> ? [ToolLogEntry.fromJson(log)] : const [],
          sessionId: sid,
        );
      case 'tool_logs':
        return AgentEvent(
          type: AgentEventType.toolLogs,
          logs: _list(json['logs'], ToolLogEntry.fromJson),
        );
      case 'processes':
        return AgentEvent(
          type: AgentEventType.processes,
          processes: _list(json['processes'], ProcEntry.fromJson),
        );
      case 'error':
        return AgentEvent(
          type: AgentEventType.error,
          message: json['message'] as String? ?? 'Error desconocido',
          sessionId: sid,
        );
      default:
        return const AgentEvent(type: AgentEventType.unknown);
    }
  }

  static List<T> _list<T>(Object? raw, T Function(Map<String, dynamic>) parse) {
    if (raw is! List) return const [];
    return raw.whereType<Map<String, dynamic>>().map(parse).toList();
  }

  factory AgentEvent.fromRawJson(String raw) {
    final decoded = jsonDecode(raw) as Map<String, dynamic>;
    return AgentEvent.fromJson(decoded);
  }
}

/// Tool call waiting for approval from the phone.
class PermissionRequest {
  final String id;
  final String tool;
  final String detail;
  final String workspace;
  final DateTime receivedAt;

  const PermissionRequest({
    required this.id,
    required this.tool,
    required this.detail,
    required this.workspace,
    required this.receivedAt,
  });
}

/// Mensaje en el historial conversacional del cliente móvil.
class ChatMessage {
  final String id;
  final bool isUser;
  final String text;
  final String toolStatus;
  final bool isStreaming;
  final bool isError;
  final DateTime timestamp;

  const ChatMessage({
    required this.id,
    required this.isUser,
    required this.text,
    this.toolStatus = '',
    this.isStreaming = false,
    this.isError = false,
    required this.timestamp,
  });

  ChatMessage copyWith({
    String? text,
    String? toolStatus,
    bool? isStreaming,
    bool? isError,
  }) {
    return ChatMessage(
      id: id,
      isUser: isUser,
      text: text ?? this.text,
      toolStatus: toolStatus ?? this.toolStatus,
      isStreaming: isStreaming ?? this.isStreaming,
      isError: isError ?? this.isError,
      timestamp: timestamp,
    );
  }
}

/// One tool call of AGY or Claude, with its result once it arrives.
class ToolLogEntry {
  final String id;
  final String engine;
  final String tool;
  final String input;
  final String output;

  /// running, done, error or info.
  final String status;

  /// Work the CLI left running while it went on (Bash run_in_background).
  final bool background;

  /// Tool call ID of the subagent that made this call, empty for the main agent.
  final String parent;
  final DateTime receivedAt;

  const ToolLogEntry({
    required this.id,
    required this.engine,
    required this.tool,
    required this.input,
    required this.output,
    required this.status,
    required this.background,
    required this.parent,
    required this.receivedAt,
  });

  factory ToolLogEntry.fromJson(Map<String, dynamic> json) => ToolLogEntry(
    id: json['id'] as String? ?? '',
    engine: json['engine'] as String? ?? '',
    tool: json['tool'] as String? ?? '',
    input: json['input'] as String? ?? '',
    output: json['output'] as String? ?? '',
    status: json['status'] as String? ?? '',
    background: json['background'] as bool? ?? false,
    parent: json['parent'] as String? ?? '',
    receivedAt: DateTime.now(),
  );

  /// Lays a later update (usually the result) over this call; empty fields keep their value.
  ToolLogEntry merge(ToolLogEntry u) => ToolLogEntry(
    id: id,
    engine: u.engine.isNotEmpty ? u.engine : engine,
    tool: u.tool.isNotEmpty ? u.tool : tool,
    input: u.input.isNotEmpty ? u.input : input,
    output: u.output.isNotEmpty ? u.output : output,
    status: u.status.isNotEmpty ? u.status : status,
    background: background || u.background,
    parent: u.parent.isNotEmpty ? u.parent : parent,
    receivedAt: receivedAt,
  );
}

/// One OS process started, directly or not, by AGY or Claude on the PC.
class ProcEntry {
  final int pid;
  final int ppid;
  final String cmd;
  final String state;
  final double cpu;
  final double rssMb;
  final int elapsedSeconds;
  final String engine;

  /// The agy/claude CLI itself.
  final bool root;

  /// Still alive after the run that started it ended.
  final bool orphan;

  const ProcEntry({
    required this.pid,
    required this.ppid,
    required this.cmd,
    required this.state,
    required this.cpu,
    required this.rssMb,
    required this.elapsedSeconds,
    required this.engine,
    required this.root,
    required this.orphan,
  });

  factory ProcEntry.fromJson(Map<String, dynamic> json) => ProcEntry(
    pid: (json['pid'] as num?)?.toInt() ?? 0,
    ppid: (json['ppid'] as num?)?.toInt() ?? 0,
    cmd: json['cmd'] as String? ?? '',
    state: json['state'] as String? ?? '',
    cpu: (json['cpu'] as num?)?.toDouble() ?? 0,
    rssMb: (json['rss_mb'] as num?)?.toDouble() ?? 0,
    elapsedSeconds: (json['elapsed'] as num?)?.toInt() ?? 0,
    engine: json['engine'] as String? ?? '',
    root: json['root'] as bool? ?? false,
    orphan: json['orphan'] as bool? ?? false,
  );
}
