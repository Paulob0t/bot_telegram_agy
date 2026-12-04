import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'package:flutter/foundation.dart';
import 'package:open_filex/open_filex.dart';
import 'package:path_provider/path_provider.dart';

import '../features/avatar3d/models/avatar3d_state.dart';
import '../models/agent_event.dart';
import 'gist_discovery_service.dart';
import 'hub_credentials_store.dart';
import 'chat_history_store.dart';
import 'e2e_box.dart';
import 'notifications.dart';
import 'pc_http_api.dart';

const int currentAppBuildNumber = int.fromEnvironment(
  'APP_BUILD',
  defaultValue: 25,
);

/// Sesión aislada (proyecto + resume/chat) con su propio historial y TTL de 1h.
class SessionEntry {
  final String id;
  final String project;
  final String title;
  DateTime lastActivity;
  final List<ChatMessage> messages;
  bool isWorking;
  bool hasUnread;

  SessionEntry({
    required this.id,
    required this.project,
    required this.title,
    DateTime? lastActivity,
    List<ChatMessage>? messages,
    this.isWorking = false,
    this.hasUnread = false,
  })  : lastActivity = lastActivity ?? DateTime.now(),
        messages = messages ?? [];

  String get displayLabel => project.isNotEmpty ? '$project · $title' : title;
}

/// Cliente WebSocket resiliente con reconexión exponencial y sincronización
/// directa con la State Machine de Rive (`idle`, `listening`, `thinking`, `speaking`, `sleeping`).
class AgyWsClient extends ChangeNotifier {
  String _wsUrl;
  String _bearerToken;
  String _userId;

  WebSocket? _socket;
  StreamSubscription<dynamic>? _subscription;
  Timer? _reconnectTimer;

  bool _disposed = false;
  bool _manualDisconnect = false;
  bool _isConnecting = false;
  int _retryAttempt = 0;

  CharacterState _characterState = CharacterState.sleeping;
  final List<ChatMessage> _messages = [];
  final List<ChatMessage> _notifications = [];
  final List<PermissionRequest> _pendingPermissions = [];
  final List<QuestionRequest> _pendingQuestions = [];
  final List<ToolLogEntry> _toolLogs = [];

  /// Encrypts hub traffic end to end; null when the APK was built without E2E_KEY.
  final E2EBox? _e2e = E2EBox.fromEnvironment();
  bool _viaHub = false;
  String _lastHubUrl = '';
  // Attempts left at a short delay after the Gist named a new hub URL.
  int _fastRetries = 0;
  // Offline alerts: hub status flips and long losses of the hub connection itself.
  static const _offlineAlertAfter = Duration(minutes: 2);
  Timer? _offlineAlertTimer;
  bool _offlineAlerted = false;
  bool _everConnected = false;
  // Chains keep frames in order even though encryption is asynchronous.
  Future<void> _sendChain = Future.value();
  Future<void> _recvChain = Future.value();
  List<ProcEntry> _processes = const [];
  List<ScheduleJob> _schedules = const [];
  static const _toolLogKeep = 300;
  int _unreadNotifications = 0;
  String? _lastError;
  bool isAppInForeground = true;
  HubCredentials? _hubCreds;
  bool _needsSetup = false;

  /// True when neither the hub nor a direct URL is configured.
  bool get needsSetup => _needsSetup;
  HubCredentials? get hubCredentials => _hubCreds;
  String _hubStatusText = '';
  String _activeWorker = '';
  bool _debugMode = false;
  final List<String> _debugLogs = [];
  final List<SessionEntry> _sessions = [];
  String? _activeSessionId;
  String? _streamingTargetSessionId;
  final Map<String, String> _sessionStreamingMsgIds = {};
  Completer<Map<String, dynamic>>? _optionsCompleter;

  Future<Map<String, dynamic>?> fetchOptionsOverWs(String cmd) async {
    if (!isConnected) return null;
    _optionsCompleter?.completeError(Exception('cancelled'));
    final c = Completer<Map<String, dynamic>>();
    _optionsCompleter = c;
    _send(
      jsonEncode({
        'text': '__options__:$cmd',
        'session_id': _activeSessionId ?? 'default',
      }),
    );
    try {
      return await c.future.timeout(const Duration(seconds: 8));
    } catch (_) {
      return null;
    } finally {
      if (_optionsCompleter == c) {
        _optionsCompleter = null;
      }
    }
  }

  bool _updateAvailable = false;
  String _availableVersion = '';

  final Duration connectTimeout;
  final Duration pingInterval;
  final int maxBackoffSeconds;

  AgyWsClient({
    required String wsUrl,
    required String bearerToken,
    String userId = 'paulo_mobile',
    this.connectTimeout = const Duration(seconds: 5),
    this.pingInterval = const Duration(seconds: 20),
    this.maxBackoffSeconds = 30,
  })  : _wsUrl = wsUrl.trim(),
        _bearerToken = bearerToken.trim(),
        _userId = userId {
    unawaited(_loadLocalHistory());
  }

  String get wsUrl => _wsUrl;
  String get bearerToken => _bearerToken;
  bool get isConnected =>
      _socket != null && _socket!.readyState == WebSocket.open;
  bool get isConnecting => _isConnecting;
  int get retryAttempt => _retryAttempt;
  CharacterState get characterState => _characterState;

  AgentActivity _activity = AgentActivity.idle;

  /// A pending tool approval outranks whatever the PC reports: the agent is blocked on us.
  AgentActivity get activity => _pendingPermissions.isEmpty
      ? _activity
      : AgentActivity(
          state: Avatar3DState.awaitingApproval,
          label: 'Esperando tu OK · ${_pendingPermissions.first.tool}',
          detail: _pendingPermissions.first.detail,
          engine: _activity.engine,
        );
  List<ChatMessage> get messages => List.unmodifiable(_messages);
  List<ChatMessage> get notifications => List.unmodifiable(_notifications);
  List<PermissionRequest> get pendingPermissions =>
      List.unmodifiable(_pendingPermissions);

  /// Questions Claude sessions of the PC are waiting on, oldest first.
  List<QuestionRequest> get pendingQuestions =>
      List.unmodifiable(_pendingQuestions);

  /// Answers a question request; null [answers] leaves it to the terminal.
  /// Returns false when the socket is down.
  bool respondQuestion(String id, Map<String, String>? answers) {
    if (!isConnected) return false;
    try {
      _send(
        jsonEncode({
          'text': '__ans__:$id:${answers == null ? 'pc' : jsonEncode(answers)}',
          'session_id': _activeSessionId ?? 'default',
        }),
      );
    } catch (_) {
      return false;
    }
    _pendingQuestions.removeWhere((q) => q.id == id);
    LocalNotifier.cancelQuestion(id);
    notifyListeners();
    return true;
  }

  /// Tool calls of AGY and Claude, oldest first; finished ones expire after
  /// [ToolLogEntry.finishedTtl].
  List<ToolLogEntry> get toolLogs {
    final now = DateTime.now();
    _toolLogs.removeWhere((l) => l.expired(now));
    return List.unmodifiable(_toolLogs);
  }

  /// Tasks the Claude sessions of the PC scheduled (CronCreate), active first.
  List<ScheduleJob> get schedules => _schedules;

  /// Processes AGY or Claude started on the PC, including the ones still alive after their run.
  List<ProcEntry> get processes => _processes;

  /// Asks the PC for the current timeline and processes (the activity panel calls it on open).
  bool requestActivitySnapshot() => _sendControl('/procs');

  /// Cancels a task scheduled with agente-bot programar.
  bool cancelSchedule(String id) => _sendControl('/programadas cancelar $id');

  /// Kills a process started by AGY or Claude; the PC refuses any other PID.
  bool killProcess(int pid) => _sendControl('/kill $pid');

  bool _sendControl(String text) {
    if (!isConnected) return false;
    try {
      _send(
        jsonEncode({
          'user_id': _userId,
          'text': text,
          'timestamp': DateTime.now().millisecondsSinceEpoch ~/ 1000,
          'session_id': _activeSessionId ?? 'default',
        }),
      );
      return true;
    } catch (_) {
      return false;
    }
  }

  void _upsertToolLog(ToolLogEntry e) {
    final i = _toolLogs.indexWhere((l) => l.id == e.id);
    if (i >= 0) {
      _toolLogs[i] = _toolLogs[i].merge(e);
      return;
    }
    _toolLogs.add(e);
    if (_toolLogs.length > _toolLogKeep) {
      _toolLogs.removeRange(0, _toolLogs.length - _toolLogKeep);
    }
  }

  /// Answers a tool approval request. Returns false when the socket is down.
  bool respondPermission(String id, bool allow) {
    if (!isConnected) return false;
    try {
      _send(
        jsonEncode({
          'text': '__perm__:$id:${allow ? 'allow' : 'deny'}',
          'session_id': _activeSessionId ?? 'default',
        }),
      );
    } catch (_) {
      return false;
    }
    _pendingPermissions.removeWhere((p) => p.id == id);
    LocalNotifier.cancelPermission(id);
    notifyListeners();
    return true;
  }

  int get unreadNotifications => _unreadNotifications;
  String? get lastError => _lastError;
  String get hubStatusText => _hubStatusText;
  String get activeWorker => _activeWorker;
  bool get debugMode => _debugMode;
  List<String> get debugLogs => List.unmodifiable(_debugLogs);

  void setDebugMode(bool enabled) {
    _debugMode = enabled;
    if (enabled) {
      _addDebugLog(
        'Debug activado (worker: ${_activeWorker.isEmpty ? "?" : _activeWorker})',
      );
    }
    notifyListeners();
  }

  void clearDebugLogs() {
    _debugLogs.clear();
    notifyListeners();
  }

  void _addDebugLog(String line) {
    if (!_debugMode) return;
    final now = DateTime.now();
    final ts =
        '${now.hour.toString().padLeft(2, '0')}:${now.minute.toString().padLeft(2, '0')}:${now.second.toString().padLeft(2, '0')}';
    _debugLogs.add('[$ts] $line');
    if (_debugLogs.length > 80) {
      _debugLogs.removeAt(0);
    }
  }

  List<SessionEntry> get sessions {
    _pruneIdleSessions();
    return List.unmodifiable(_sessions);
  }

  SessionEntry? get activeSession {
    if (_activeSessionId == null) return null;
    for (final s in _sessions) {
      if (s.id == _activeSessionId) return s;
    }
    return null;
  }

  void _pruneIdleSessions() {
    final cutoff = DateTime.now().subtract(const Duration(hours: 24));
    _sessions.removeWhere((s) => s.lastActivity.isBefore(cutoff));
    if (_activeSessionId != null &&
        !_sessions.any((s) => s.id == _activeSessionId)) {
      _activeSessionId = null;
    }
  }

  void openSession({
    required String id,
    required String project,
    required String title,
  }) {
    _pruneIdleSessions();
    if (_activeSessionId != null) {
      for (final s in _sessions) {
        if (s.id == _activeSessionId) {
          s.messages
            ..clear()
            ..addAll(_messages);
          s.lastActivity = DateTime.now();
          break;
        }
      }
    } else if (_messages.isNotEmpty) {
      final defEntry = SessionEntry(
        id: 'default',
        project: 'Principal',
        title: 'Chat inicial',
      )..messages.addAll(_messages);
      _sessions.insert(0, defEntry);
      _streamingTargetSessionId ??= 'default';
    }
    final existingIdx = _sessions.indexWhere((s) => s.id == id);
    if (existingIdx >= 0) {
      final s = _sessions[existingIdx];
      s.lastActivity = DateTime.now();
      s.hasUnread = false;
      _activeSessionId = s.id;
      _messages
        ..clear()
        ..addAll(s.messages);
    } else {
      final entry = SessionEntry(id: id, project: project, title: title);
      _sessions.insert(0, entry);
      _activeSessionId = entry.id;
      _messages.clear();
    }
    unawaited(_saveLocalHistory());
    notifyListeners();
  }

  void killSession(String id) {
    _sessions.removeWhere((s) => s.id == id);
    if (_activeSessionId == id) {
      _activeSessionId = null;
      _messages.clear();
      stopExecution();
    }
    unawaited(_saveLocalHistory());
    notifyListeners();
  }

  bool get updateAvailable => _updateAvailable;
  String get availableVersion => _availableVersion;

  /// Limpia los mensajes locales (al cambiar de proyecto o sesión /resume).
  void clearMessages() {
    _messages.clear();
    notifyListeners();
  }

  /// Guarda credenciales del Hub Relay y reconecta usando Gist Discovery.
  Future<void> configureHubRelay(HubCredentials creds) async {
    _hubCreds = creds;
    await HubCredentialsStore.save(creds);
    _retryAttempt = 0;
    await disconnect();
    await connect();
  }

  /// Actualiza endpoint y Bearer Token en caliente y reconecta.
  Future<void> updateCredentials({
    required String wsUrl,
    required String bearerToken,
    String? userId,
  }) async {
    _wsUrl = wsUrl.trim();
    _bearerToken = bearerToken.trim();
    await HubCredentialsStore.saveDirect(_wsUrl, _bearerToken);
    if (userId != null && userId.trim().isNotEmpty) {
      _userId = userId.trim();
    }
    _retryAttempt = 0;
    await disconnect();
    await connect();
  }

  /// Conecta al Hub Relay o al servidor Go configurado.
  Future<void> connect() async {
    if (_disposed || _isConnecting || isConnected) return;
    _manualDisconnect = false;
    _isConnecting = true;
    notifyListeners();

    try {
      _hubCreds ??= await HubCredentialsStore.load();
      if (_wsUrl.isEmpty) {
        final (url, tok) = await HubCredentialsStore.loadDirect();
        _wsUrl = url;
        if (_bearerToken.isEmpty) _bearerToken = tok;
      }
      final hubReady =
          _hubCreds != null && _hubCreds!.enabled && _hubCreds!.isComplete;
      if (!hubReady && _wsUrl.isEmpty) {
        // Nothing configured yet: wait for the settings sheet instead of retrying forever.
        _needsSetup = true;
        _isConnecting = false;
        _hubStatusText = 'Sin configurar';
        notifyListeners();
        return;
      }
      _needsSetup = false;
      WebSocket ws;
      if (hubReady) {
        _hubStatusText = 'Buscando Hub...';
        notifyListeners();
        final hubUrl = await GistDiscoveryService().fetchActiveHubUrl(
          gistId: _hubCreds!.gistId,
          gistToken: _hubCreds!.gistToken,
        );
        if (hubUrl != _lastHubUrl) {
          // A new tunnel: retry it quickly instead of waiting out the backoff.
          _lastHubUrl = hubUrl;
          _fastRetries = 5;
        }
        final clientWsUrl = GistDiscoveryService.toClientWsUrl(hubUrl);
        ws = await WebSocket.connect(
          clientWsUrl,
          headers: {'Authorization': 'Bearer ${_hubCreds!.hubSecret}'},
        ).timeout(connectTimeout);
        _hubStatusText = 'Conectado al Hub';
        _viaHub = true;
      } else {
        _viaHub = false;
        ws = await WebSocket.connect(
          _wsUrl,
          headers: {'Authorization': 'Bearer $_bearerToken'},
        ).timeout(connectTimeout);
      }

      if (_disposed || _manualDisconnect) {
        await ws.close();
        return;
      }

      ws.pingInterval = pingInterval;
      _socket = ws;
      _isConnecting = false;
      _retryAttempt = 0;
      _lastError = null;
      _everConnected = true;
      _offlineAlertTimer?.cancel();
      if (_offlineAlerted) {
        _offlineAlerted = false;
        LocalNotifier.show(
            'Conexión restablecida', 'HyprAgent volvió a conectar con tu PC.');
      }
      _setCharacterState(CharacterState.idle);
      unawaited(_checkAndInstallUpdate());

      _subscription = ws.listen(
        _onIncoming,
        onError: (Object err) {
          _lastError = err.toString();
          _handleDisconnect();
        },
        onDone: _handleDisconnect,
        cancelOnError: true,
      );
    } catch (err) {
      _isConnecting = false;
      _lastError = err.toString();
      _handleDisconnect();
    }
  }

  /// Cierra la conexión voluntariamente sin disparar reconexión automática.
  Future<void> disconnect() async {
    _manualDisconnect = true;
    _reconnectTimer?.cancel();
    _reconnectTimer = null;
    await _subscription?.cancel();
    _subscription = null;
    final old = _socket;
    _socket = null;
    _isConnecting = false;
    _setCharacterState(CharacterState.sleeping);
    if (old != null) {
      try {
        await old.close();
      } catch (_) {}
    }
  }

  /// Cambia a `listening` cuando el usuario está escribiendo o hablando en el micrófono,
  /// siempre que el agente esté conectado y en reposo (`idle`).
  void setUserListening(bool listening) {
    if (!isConnected) return;
    if (listening && _characterState == CharacterState.idle) {
      _setCharacterState(CharacterState.listening);
    } else if (!listening && _characterState == CharacterState.listening) {
      _setCharacterState(CharacterState.idle);
    }
  }

  /// Envía un prompt con el contrato `{ "user_id", "text", "timestamp" }`.
  bool sendPrompt(String rawText) {
    final text = rawText.trim();
    if (text.isEmpty || !isConnected) return false;

    if (text == '/new') {
      _messages.clear();
      unawaited(_saveLocalHistory());
    }

    final now = DateTime.now();
    _messages.add(
      ChatMessage(
        id: 'u_${now.microsecondsSinceEpoch}',
        isUser: true,
        text: text,
        timestamp: now,
      ),
    );
    final isControlCmd = text.startsWith('/cd ') ||
        text.startsWith('/resume ') ||
        text.startsWith('/model ') ||
        text == '/new' ||
        text == '/stop' ||
        text == '/claude' ||
        text == '/agy';
    if (!isControlCmd) {
      _streamingTargetSessionId = _activeSessionId;
      for (final s in _sessions) {
        if (s.id == (_activeSessionId ?? 'default')) {
          s.isWorking = true;
          s.hasUnread = false;
          break;
        }
      }
    }

    final payload = jsonEncode({
      'user_id': _userId,
      'text': text,
      'timestamp': now.millisecondsSinceEpoch ~/ 1000,
      'session_id': _activeSessionId ?? 'default',
    });

    try {
      _send(payload);
      _addDebugLog(
        '→ send: ${text.length > 40 ? "${text.substring(0, 40)}…" : text}',
      );
      if (!isControlCmd) _setCharacterState(CharacterState.thinking);
      notifyListeners();
      return true;
    } catch (err) {
      _lastError = err.toString();
      _handleDisconnect();
      return false;
    }
  }

  /// Envía comando `/stop` para matar inmediatamente el árbol de procesos en Go.
  void stopExecution() {
    _activity = AgentActivity.idle;
    _setCharacterState(CharacterState.idle);
    if (!isConnected) return;
    final payload = jsonEncode({
      'user_id': _userId,
      'text': '/stop',
      'timestamp': DateTime.now().millisecondsSinceEpoch ~/ 1000,
    });
    try {
      _send(payload);
    } catch (_) {}
  }

  PcHttpApi get _api => PcHttpApi(
        wsUrl: _wsUrl,
        token: _bearerToken,
        hub: _viaHub ? _hubHttp : null,
      );

  final Map<String, Completer<HubHttpResponse>> _httpPending = {};
  int _httpSeq = 0;

  /// Runs an HTTP call on the PC through the hub WebSocket (sealed end to end).
  Future<HubHttpResponse> _hubHttp({
    required String method,
    required String path,
    Map<String, String>? query,
    Map<String, String> fields = const {},
    String? filePath,
    required Duration timeout,
  }) async {
    if (!isConnected) throw const PcApiException('Sin conexión con la PC');
    final id = 'h${DateTime.now().microsecondsSinceEpoch}_${_httpSeq++}';
    final file = filePath == null ? null : File(filePath);
    final completer = Completer<HubHttpResponse>();
    _httpPending[id] = completer;
    try {
      _send(
        jsonEncode({
          'type': 'http',
          'id': id,
          'method': method,
          'path': path,
          if (query != null) 'query': query,
          'fields': fields,
          if (file != null) 'file_name': file.uri.pathSegments.last,
          if (file != null) 'file_b64': base64.encode(await file.readAsBytes()),
        }),
      );
      return await completer.future.timeout(timeout);
    } on TimeoutException {
      throw const PcApiException('La PC no respondió a tiempo');
    } finally {
      _httpPending.remove(id);
    }
  }

  void _reportError(String message) {
    _lastError = message;
    notifyListeners();
  }

  /// Uploads several images and sends one prompt that references all saved paths.
  Future<bool> uploadAttachmentsWithPrompt(
    List<String> filePaths,
    String promptText,
  ) async {
    if (filePaths.isEmpty) return sendPrompt(promptText);
    try {
      final saved = [for (final f in filePaths) (await _api.upload(f)).path];
      final header =
          saved.map((p) => '[Imagen adjunta guardada en: $p]').join('\n');
      final instr = promptText.trim().isNotEmpty
          ? promptText.trim()
          : 'Por favor analiza esta imagen.';
      return sendPrompt('$header\n\n$instr');
    } catch (err) {
      _reportError('Error subiendo captura: $err');
      return false;
    }
  }

  /// Uploads a file to the PC and optionally asks the agent to analyze it.
  Future<bool> uploadFile(
    String filePath, {
    String target = 'cache',
    bool analyzeWithAI = false,
    String caption = '',
  }) async {
    try {
      final saved = await _api.upload(filePath, target: target);
      if (analyzeWithAI) {
        final instr = caption.trim().isNotEmpty
            ? caption.trim()
            : 'Por favor analiza este archivo.';
        return sendPrompt(
          '[Archivo adjunto guardado en: ${saved.path}]\n\n$instr',
        );
      }
      _addSystemMessage(
        'up',
        'Archivo `${saved.fileName}` guardado en:\n`${saved.path}`',
      );
      return true;
    } catch (err) {
      _reportError('Error subiendo archivo: $err');
      return false;
    }
  }

  /// Asks the PC to design character variants from a photo.
  Future<List<GeminiAvatarProfile>> generateAvatarVariantsFromPhoto(
    String filePath,
  ) async {
    try {
      final decoded = await _api.avatarFromPhoto(filePath);
      final rawList = decoded['variants'] as List?;
      if (rawList != null && rawList.isNotEmpty) {
        return rawList
            .whereType<Map<String, dynamic>>()
            .map(GeminiAvatarProfile.fromJson)
            .toList();
      }
      final traits = decoded['traits'] as Map<String, dynamic>?;
      return traits == null ? const [] : [GeminiAvatarProfile.fromJson(traits)];
    } catch (err) {
      _reportError('Error generando personaje: $err');
      return const [];
    }
  }

  /// Obsidian vault listing or note content; null when the PC is unreachable.
  Future<Map<String, dynamic>?> fetchObsidian({String relPath = ''}) async {
    try {
      return await _api.obsidian(relPath);
    } catch (_) {
      return null;
    }
  }

  void _addSystemMessage(String idPrefix, String text, {bool isError = false}) {
    _messages.add(
      ChatMessage(
        id: '${idPrefix}_${DateTime.now().microsecondsSinceEpoch}',
        isUser: false,
        text: text,
        isError: isError,
        timestamp: DateTime.now(),
      ),
    );
    notifyListeners();
  }

  /// Writes one JSON message, encrypted when it travels through the hub.
  void _send(String json) {
    final socket = _socket;
    if (socket == null) throw StateError('socket cerrado');
    final box = _e2e;
    if (box == null || !_viaHub) {
      socket.add(json);
      return;
    }
    _sendChain = _sendChain.then((_) async {
      try {
        final sealed = await box.seal(json);
        if (identical(_socket, socket)) socket.add(sealed);
      } catch (err) {
        _addDebugLog('e2e: no se pudo cifrar: $err');
      }
    });
  }

  /// Decrypts hub frames before handling them. Through the hub, only the hub's own
  /// status frames may arrive in plaintext: anything else could be forged in transit.
  void _onIncoming(dynamic raw) {
    final box = _e2e;
    if (raw is! String || box == null || !_viaHub) {
      _onRawFrame(raw);
      return;
    }
    if (!E2EBox.isEnvelope(raw)) {
      if (raw.contains('"hub_status"') || raw.contains('"worker_offline"')) {
        _onRawFrame(raw);
      } else {
        _addDebugLog('e2e: descartado frame sin cifrar');
      }
      return;
    }
    _recvChain = _recvChain.then((_) async {
      try {
        _onRawFrame(await box.open(raw));
      } catch (err) {
        _addDebugLog('e2e: frame descartado: $err');
      }
    });
  }

  void _onRawFrame(dynamic raw) {
    if (raw is! String || raw.trim().isEmpty) return;
    if (raw.contains('"worker_offline"')) {
      _hubStatusText = 'PC Desconectada / worker_offline';
      _lastError = _hubStatusText;
      notifyListeners();
    }
    try {
      final decoded = jsonDecode(raw);
      if (decoded is Map<String, dynamic> && decoded['type'] == 'hub_status') {
        final prevWorker = _activeWorker;
        _activeWorker = decoded['active_worker'] as String? ?? '';
        if (prevWorker == 'pc' && _activeWorker != 'pc') {
          LocalNotifier.show(
              'PC desconectada', 'El agente de la PC salió del Hub.');
        } else if (prevWorker.isNotEmpty &&
            prevWorker != 'pc' &&
            _activeWorker == 'pc') {
          LocalNotifier.show(
              'PC conectada', 'El agente de la PC volvió al Hub.');
        }
        _addDebugLog('← hub_status: $_activeWorker');
        if (_activeWorker == 'pc') {
          _hubStatusText = 'PC conectada';
        } else if (_activeWorker == 'offline') {
          _hubStatusText = 'PC Desconectada / worker_offline';
        }
        notifyListeners();
        return;
      }
      if (decoded is Map<String, dynamic> && decoded['type'] == 'http_result') {
        final pending = _httpPending[decoded['id'] as String? ?? ''];
        if (pending != null && !pending.isCompleted) {
          pending.complete((
            status: (decoded['status'] as num?)?.toInt() ?? 500,
            body: base64.decode(decoded['body_b64'] as String? ?? ''),
          ));
        }
        return;
      }
      if (decoded is Map<String, dynamic> && decoded['type'] == 'options') {
        final data = decoded['data'];
        if (data is Map<String, dynamic> &&
            _optionsCompleter != null &&
            !_optionsCompleter!.isCompleted) {
          _optionsCompleter!.complete(data);
        }
        return;
      }
    } catch (_) {}
    try {
      final ev = AgentEvent.fromRawJson(raw);
      _addDebugLog('← ${ev.type.name}${ev.done ? " (done)" : ""}');
      switch (ev.type) {
        case AgentEventType.state:
          if (ev.state != null) {
            _setCharacterState(ev.state!);
          }
          break;

        case AgentEventType.chunk:
          _upsertStreamingMessage(ev);
          break;

        case AgentEventType.notify:
          final title = ev.title.isNotEmpty ? ev.title : 'HyprAgent';
          final body =
              ev.text.isNotEmpty ? ev.text : 'Tarea completada en tu PC';
          _notifications.add(
            ChatMessage(
              id: 'n_${DateTime.now().microsecondsSinceEpoch}',
              isUser: false,
              text: '$title\n\n$body',
              timestamp: DateTime.now(),
            ),
          );
          if (_notifications.length > 50) {
            _notifications.removeAt(0);
          }
          _unreadNotifications++;
          notifyListeners();
          LocalNotifier.show(title, body);
          break;

        case AgentEventType.error:
          _lastError = ev.message;
          _messages.add(
            ChatMessage(
              id: 'err_${DateTime.now().microsecondsSinceEpoch}',
              isUser: false,
              text: ev.message,
              isError: true,
              timestamp: DateTime.now(),
            ),
          );
          _activity = AgentActivity.idle;
          _setCharacterState(CharacterState.idle);
          break;

        case AgentEventType.agentStatus:
          if (ev.activity != null) {
            _activity = ev.activity!;
            notifyListeners();
          }
          break;

        case AgentEventType.questionRequest:
          if (ev.message.isEmpty) break;
          if (ev.done) {
            _pendingQuestions.removeWhere((q) => q.id == ev.message);
            LocalNotifier.cancelQuestion(ev.message);
          } else if (!_pendingQuestions.any((q) => q.id == ev.message) &&
              ev.questions.isNotEmpty) {
            final req = QuestionRequest(
              id: ev.message,
              workspace: ev.title,
              questions: ev.questions,
              receivedAt: DateTime.now(),
            );
            _pendingQuestions.add(req);
            LocalNotifier.showQuestion(req);
          }
          notifyListeners();
          break;

        case AgentEventType.permissionRequest:
          if (ev.message.isEmpty) break;
          if (ev.done) {
            _pendingPermissions.removeWhere((p) => p.id == ev.message);
            LocalNotifier.cancelPermission(ev.message);
          } else if (!_pendingPermissions.any((p) => p.id == ev.message)) {
            _pendingPermissions.add(
              PermissionRequest(
                id: ev.message,
                tool: ev.toolStatus,
                detail: ev.text,
                workspace: ev.title,
                receivedAt: DateTime.now(),
              ),
            );
            LocalNotifier.showPermission(
              ev.message,
              ev.toolStatus,
              ev.text,
              ev.title,
            );
          }
          notifyListeners();
          break;

        case AgentEventType.toolLog:
          for (final l in ev.logs) {
            _upsertToolLog(l);
          }
          notifyListeners();
          break;

        case AgentEventType.toolLogs:
          for (final l in ev.logs) {
            _upsertToolLog(l);
          }
          notifyListeners();
          break;

        case AgentEventType.processes:
          _processes = ev.processes;
          notifyListeners();
          break;

        case AgentEventType.schedules:
          _schedules = ev.schedules;
          notifyListeners();
          break;

        case AgentEventType.unknown:
          break;
      }
    } catch (err) {
      _lastError = 'Frame inválido: $err';
      notifyListeners();
    }
  }

  void _upsertStreamingMessage(AgentEvent ev) {
    if (ev.text.isEmpty && ev.toolStatus.isEmpty && !ev.done) return;

    final currentSid = _activeSessionId ?? 'default';
    final sid = ev.sessionId.isNotEmpty
        ? ev.sessionId
        : (_streamingTargetSessionId ?? currentSid);
    final targetList = (sid != currentSid)
        ? (_sessions.where((s) => s.id == sid).firstOrNull?.messages ??
            _messages)
        : _messages;

    final streamId = _sessionStreamingMsgIds[sid];
    if (streamId == null) {
      final id = 'a_${DateTime.now().microsecondsSinceEpoch}';
      if (!ev.done) {
        _sessionStreamingMsgIds[sid] = id;
      }
      targetList.add(
        ChatMessage(
          id: id,
          isUser: false,
          text: ev.text,
          toolStatus: ev.toolStatus,
          isStreaming: !ev.done,
          timestamp: DateTime.now(),
        ),
      );
    } else {
      final idx = targetList.lastIndexWhere((m) => m.id == streamId);
      if (idx != -1) {
        final prev = targetList[idx];
        targetList[idx] = prev.copyWith(
          text: ev.text.isNotEmpty ? ev.text : prev.text,
          toolStatus: ev.done ? '' : ev.toolStatus,
          isStreaming: !ev.done,
        );
      }
    }

    if (ev.done) {
      _sessionStreamingMsgIds.remove(sid);
      if (_streamingTargetSessionId == sid) {
        _streamingTargetSessionId = null;
      }
      for (final s in _sessions) {
        if (s.id == sid) {
          s.isWorking = false;
          if (sid != currentSid &&
              !ev.text.startsWith('Proyecto cambiado a ') &&
              !ev.text.startsWith('Sesión reanudada: ')) {
            s.hasUnread = true;
          }
          break;
        }
      }
      _streamingTargetSessionId = _activeSessionId;
      _activity = AgentActivity.idle;
      if (sid == currentSid && _characterState == CharacterState.thinking) {
        _characterState = CharacterState.idle;
      }
      unawaited(_saveLocalHistory());
      if (!isAppInForeground && ev.text.trim().isNotEmpty) {
        final lines = ev.text.trim().split('\n');
        final title = lines.first.length > 50
            ? '${lines.first.substring(0, 50)}…'
            : lines.first;
        final body = lines.length > 1
            ? lines.sublist(1).join(' ').trim()
            : ev.text.trim();
        LocalNotifier.show(title, body.isEmpty ? 'Tarea completada' : body);
      }
    }
    notifyListeners();
  }

  void _handleDisconnect() {
    // The PC may have killed or ended them while offline; the next snapshot refills it.
    _processes = const [];
    _schedules = const [];
    _subscription?.cancel();
    _subscription = null;
    _socket = null;
    _isConnecting = false;
    // The server only broadcasts once; after a reconnect these buttons could never resolve.
    for (final p in _pendingPermissions) {
      LocalNotifier.cancelPermission(p.id);
    }
    _pendingPermissions.clear();
    // Still pending questions come back in the PC's snapshot on reconnect.
    for (final q in _pendingQuestions) {
      LocalNotifier.cancelQuestion(q.id);
    }
    _pendingQuestions.clear();

    // Si la PC se suspende o pierde conexión, el personaje pasa a sleeping
    _setCharacterState(CharacterState.sleeping);

    if (!_disposed && !_manualDisconnect) {
      if (_everConnected &&
          !_offlineAlerted &&
          !(_offlineAlertTimer?.isActive ?? false)) {
        _offlineAlertTimer = Timer(_offlineAlertAfter, () {
          if (isConnected || _disposed || _manualDisconnect) return;
          _offlineAlerted = true;
          LocalNotifier.show('Sin conexión con la PC',
              'Llevo 2 min sin poder conectar. Sigo reintentando.');
        });
      }
      _scheduleExponentialReconnect();
    }
  }

  void _scheduleExponentialReconnect() {
    _reconnectTimer?.cancel();
    // Backoff exponencial: 1s, 2s, 4s, 8s, 16s, máx 30s; 2s seguidos tras una URL nueva del Hub.
    var expSeconds = min(maxBackoffSeconds, 1 << min(_retryAttempt, 5));
    if (_fastRetries > 0) {
      _fastRetries--;
      expSeconds = 2;
    }
    _retryAttempt++;
    _reconnectTimer = Timer(Duration(seconds: expSeconds), () {
      connect();
    });
    notifyListeners();
  }

  /// Called when the app comes to the foreground: skip the pending backoff.
  void reconnectNowIfNeeded() {
    if (isConnected || _isConnecting || _manualDisconnect || _disposed) return;
    _reconnectTimer?.cancel();
    _retryAttempt = 0;
    connect();
  }

  void markNotificationsRead() {
    if (_unreadNotifications > 0) {
      _unreadNotifications = 0;
      notifyListeners();
    }
  }

  void clearNotifications() {
    _notifications.clear();
    _unreadNotifications = 0;
    notifyListeners();
  }

  void deleteMessage(String id) {
    _messages.removeWhere((m) => m.id == id);
    unawaited(_saveLocalHistory());
    notifyListeners();
  }

  Future<void> _loadLocalHistory() async {
    final savedSessions = await ChatHistoryStore.loadSessions();
    if (_sessions.isEmpty && savedSessions.sessions.isNotEmpty) {
      _sessions.addAll(savedSessions.sessions);
      _activeSessionId ??= savedSessions.activeId;
    }
    final saved = await ChatHistoryStore.load();
    if (_messages.isEmpty && saved.isNotEmpty) _messages.addAll(saved);
    notifyListeners();
  }

  Future<void> _saveLocalHistory() async {
    // The active chat's messages live in _messages; sync them into its entry first.
    for (final s in _sessions) {
      if (s.id == _activeSessionId) {
        s.messages
          ..clear()
          ..addAll(_messages);
      }
    }
    await ChatHistoryStore.save(_messages);
    await ChatHistoryStore.saveSessions(_sessions, _activeSessionId);
  }

  Future<void> _checkAndInstallUpdate() async {
    try {
      final data = await _api.version();
      final serverBuild = (data['build'] as num?)?.toInt() ?? 0;
      final apkExists = data['apk_exists'] as bool? ?? false;
      final available = apkExists && serverBuild > currentAppBuildNumber;
      if (!available && !_updateAvailable) return;
      _updateAvailable = available;
      if (available)
        _availableVersion = data['version'] as String? ?? 'v$serverBuild';
      notifyListeners();
    } catch (_) {
      // No update info: tests, or a PC without /version.
    }
  }

  Future<void> installAvailableUpdate() async {
    try {
      _addSystemMessage(
        'ota',
        '⏳ Descargando actualización ($_availableVersion)...',
      );
      final dir = await getTemporaryDirectory();
      final apk = await _api.downloadApk(
        File('${dir.path}/paulobot-update.apk'),
      );
      final result = await OpenFilex.open(
        apk.path,
        type: 'application/vnd.android.package-archive',
      );
      if (result.type != ResultType.done) {
        throw PcApiException('${result.type.name}: ${result.message}');
      }
    } catch (err) {
      _addSystemMessage(
        'ota_err',
        '⚠️ No se pudo abrir el instalador: $err',
        isError: true,
      );
    }
  }

  void _setCharacterState(CharacterState next) {
    if (next == CharacterState.sleeping) {
      _activity = const AgentActivity(
        state: Avatar3DState.error,
        label: 'Reconectando · buscando túnel',
      );
    } else if (_activity.state == Avatar3DState.error &&
        _activity.label.startsWith('Reconectando')) {
      _activity = AgentActivity.idle;
    }
    if (_characterState != next) {
      _characterState = next;
    }
    notifyListeners();
  }

  @override
  void dispose() {
    _disposed = true;
    _reconnectTimer?.cancel();
    _offlineAlertTimer?.cancel();
    _subscription?.cancel();
    _socket?.close();
    super.dispose();
  }
}
