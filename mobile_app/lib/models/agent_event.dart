import 'dart:convert';

import '../features/avatar3d/models/avatar3d_state.dart';

/// Estados de la State Machine de Rive.
/// Cuando la PC está apagada, suspendida o sin conexión, pasa a [sleeping].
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
  schedules,
  questionRequest,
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
  final List<ScheduleJob> schedules;
  final List<AskQuestion> questions;

  const AgentEvent({
    this.questions = const [],
    this.schedules = const [],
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
          logs: log is Map<String, dynamic>
              ? [ToolLogEntry.fromJson(log)]
              : const [],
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
      // title = workspace, message = request id; done = answered or expired elsewhere.
      case 'question_request':
        return AgentEvent(
          type: AgentEventType.questionRequest,
          title: json['title'] as String? ?? '',
          message: json['message'] as String? ?? '',
          done: json['done'] as bool? ?? false,
          questions: _list(json['questions'], AskQuestion.fromJson),
        );
      case 'schedules':
        return AgentEvent(
          type: AgentEventType.schedules,
          schedules: _list(json['schedules'], ScheduleJob.fromJson),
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

  /// When the PC last changed this entry; finished entries expire from it.
  final DateTime updatedAt;

  static const finishedTtl = Duration(minutes: 15);
  static const staleRunningTtl = Duration(hours: 2);

  bool expired(DateTime now) =>
      now.difference(updatedAt) >
      (status == 'running' ? staleRunningTtl : finishedTtl);

  const ToolLogEntry({
    required this.updatedAt,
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
        updatedAt: _millis(json['at']) ?? DateTime.now(),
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
        updatedAt: u.updatedAt,
      );
}

DateTime? _millis(Object? raw) => raw is num && raw > 0
    ? DateTime.fromMillisecondsSinceEpoch(raw.toInt())
    : null;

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

  /// 'app' for a run the phone asked for, 'pc' for a session opened on the PC.
  final String source;

  /// Already exited; the PC keeps it listed for a couple of minutes.
  final bool ended;
  final int endedAgoSeconds;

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
    this.source = '',
    this.ended = false,
    this.endedAgoSeconds = 0,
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
        source: json['source'] as String? ?? '',
        ended: json['ended'] as bool? ?? false,
        endedAgoSeconds: (json['ended_ago'] as num?)?.toInt() ?? 0,
      );
}

/// One option of a question Claude asked.
class AskOption {
  final String label;
  final String description;
  const AskOption({required this.label, required this.description});

  factory AskOption.fromJson(Map<String, dynamic> json) => AskOption(
        label: json['label'] as String? ?? '',
        description: json['description'] as String? ?? '',
      );
}

/// One question of Claude's AskUserQuestion.
class AskQuestion {
  final String question;
  final String header;
  final List<AskOption> options;
  final bool multiSelect;

  const AskQuestion({
    required this.question,
    required this.header,
    required this.options,
    required this.multiSelect,
  });

  factory AskQuestion.fromJson(Map<String, dynamic> json) => AskQuestion(
        question: json['question'] as String? ?? '',
        header: json['header'] as String? ?? '',
        options: AgentEvent._list(json['options'], AskOption.fromJson),
        multiSelect: json['multiSelect'] as bool? ?? false,
      );
}

/// Questions a Claude session of the PC is waiting on.
class QuestionRequest {
  final String id;
  final String workspace;
  final List<AskQuestion> questions;
  final DateTime receivedAt;

  const QuestionRequest({
    required this.id,
    required this.workspace,
    required this.questions,
    required this.receivedAt,
  });
}

/// One past run of a scheduled job.
class ScheduleFire {
  final DateTime at;

  /// What the session said about the run, e.g. the commit hash.
  final String result;

  const ScheduleFire({required this.at, required this.result});

  factory ScheduleFire.fromJson(Map<String, dynamic> json) => ScheduleFire(
        at: _millis(json['at']) ?? DateTime.fromMillisecondsSinceEpoch(0),
        result: json['result'] as String? ?? '',
      );
}

/// A task a Claude session of the PC scheduled with CronCreate (e.g. commit every hour).
class ScheduleJob {
  final String id;
  final String engine;

  /// 'bot' for agente-bot programar (survives restarts), 'claude-session' for
  /// a CronCreate job of a Claude session of the PC.
  final String source;

  /// 'prompt' or 'command' for bot jobs.
  final String kind;
  final bool running;
  final bool cancelable;

  /// App chat that scheduled a bot job; empty when a terminal session did.
  final String sessionId;
  final String project;
  final String cron;
  final String human;
  final String prompt;
  final bool recurring;
  final DateTime? createdAt;
  final DateTime? expiresAt;
  final List<ScheduleFire> fires;

  /// Next runs, estimated from the delay Claude adds to each job.
  final List<DateTime> upcoming;

  /// Set once the job was deleted, expired or (one-shot) already ran.
  final DateTime? endedAt;

  const ScheduleJob({
    required this.id,
    required this.engine,
    this.source = '',
    this.kind = '',
    this.running = false,
    this.cancelable = false,
    this.sessionId = '',
    required this.project,
    required this.cron,
    required this.human,
    required this.prompt,
    required this.recurring,
    required this.createdAt,
    required this.expiresAt,
    required this.fires,
    required this.upcoming,
    required this.endedAt,
  });

  bool get ended => endedAt != null;

  factory ScheduleJob.fromJson(Map<String, dynamic> json) => ScheduleJob(
        id: json['id'] as String? ?? '',
        engine: json['engine'] as String? ?? 'claude',
        source: json['source'] as String? ?? '',
        kind: json['kind'] as String? ?? '',
        running: json['running'] as bool? ?? false,
        cancelable: json['cancelable'] as bool? ?? false,
        sessionId: json['session_id'] as String? ?? '',
        project: json['project'] as String? ?? '',
        cron: json['cron'] as String? ?? '',
        human: json['human'] as String? ?? '',
        prompt: json['prompt'] as String? ?? '',
        recurring: json['recurring'] as bool? ?? false,
        createdAt: _millis(json['created_at']),
        expiresAt: _millis(json['expires_at']),
        fires: AgentEvent._list(json['fires'], ScheduleFire.fromJson),
        upcoming: (json['upcoming'] is List)
            ? (json['upcoming'] as List)
                .map(_millis)
                .whereType<DateTime>()
                .toList()
            : const [],
        endedAt: _millis(json['ended_at']),
      );
}
