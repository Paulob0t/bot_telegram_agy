import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../models/agent_event.dart';
import '../../services/ws_client.dart';
import '../../theme/app_colors.dart';

/// Live view of what AGY and Claude run on the PC: OS processes (including the
/// ones left running in background and the ones of sessions opened on the PC),
/// the tasks Claude sessions scheduled, and every tool call with its output.
void showActivitySheet(BuildContext context, AgyWsClient client) {
  client.requestActivitySnapshot();
  showModalBottomSheet<void>(
    context: context,
    isScrollControlled: true,
    backgroundColor: AppColors.sheet,
    shape: sheetShape,
    builder: (ctx) => SafeArea(
      child: SizedBox(
        height: MediaQuery.of(ctx).size.height * 0.85,
        child: DefaultTabController(
          length: 3,
          child: _Clock(
            listenable: client,
            builder: (ctx) => Column(
              children: [
                const Padding(
                  padding: EdgeInsets.fromLTRB(20, 14, 20, 4),
                  child: Align(
                    alignment: Alignment.centerLeft,
                    child: Text('Actividad en la PC', style: sheetTitleStyle),
                  ),
                ),
                TabBar(
                  indicatorColor: AppColors.accent,
                  labelColor: AppColors.text,
                  unselectedLabelColor: AppColors.textMuted,
                  labelPadding: const EdgeInsets.symmetric(horizontal: 6),
                  tabs: [
                    Tab(
                        text:
                            'Procesos (${client.processes.where((p) => !p.ended).length})'),
                    Tab(
                        text:
                            'Programadas (${client.schedules.where((j) => !j.ended).length})'),
                    Tab(text: 'Herramientas (${client.toolLogs.length})'),
                  ],
                ),
                const Divider(color: AppColors.divider, height: 1),
                Expanded(
                  child: TabBarView(
                    children: [
                      _ProcessList(client: client),
                      _ScheduleList(client: client),
                      _ToolLogList(logs: client.toolLogs),
                    ],
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    ),
  );
}

/// Rebuilds on every change of [listenable] and every 20 s, so countdowns move
/// and expired entries leave even when the PC sends nothing.
class _Clock extends StatefulWidget {
  final Listenable listenable;
  final WidgetBuilder builder;
  const _Clock({required this.listenable, required this.builder});

  @override
  State<_Clock> createState() => _ClockState();
}

class _ClockState extends State<_Clock> {
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _timer =
        Timer.periodic(const Duration(seconds: 20), (_) => setState(() {}));
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
      listenable: widget.listenable, builder: (ctx, _) => widget.builder(ctx));
}

const _months = [
  'ene',
  'feb',
  'mar',
  'abr',
  'may',
  'jun',
  'jul',
  'ago',
  'sep',
  'oct',
  'nov',
  'dic'
];

String _two(int n) => n.toString().padLeft(2, '0');

/// "16:37", or "1 dic 16:37" when it is not today.
String _clockTime(DateTime t) {
  final now = DateTime.now();
  final hm = '${_two(t.hour)}:${_two(t.minute)}';
  if (t.year == now.year && t.month == now.month && t.day == now.day) return hm;
  return '${t.day} ${_months[t.month - 1]} $hm';
}

/// "en 23m", "hace 5m".
String _relative(DateTime t) {
  final d = t.difference(DateTime.now());
  final s = d.inSeconds.abs();
  final span = s < 60 ? '${s}s' : _formatElapsed(s).split(' ').first;
  return d.isNegative ? 'hace $span' : 'en $span';
}

String _formatElapsed(int s) {
  if (s < 60) return '${s}s';
  if (s < 3600) return '${s ~/ 60}m ${s % 60}s';
  return '${s ~/ 3600}h ${(s % 3600) ~/ 60}m';
}

Widget _empty(String text) => Center(
      child: Padding(
        padding: const EdgeInsets.all(24),
        child: Text(
          text,
          textAlign: TextAlign.center,
          style: const TextStyle(color: AppColors.textMuted, fontSize: 13),
        ),
      ),
    );

Widget _tag(String text, Color color) => Container(
      margin: const EdgeInsets.only(right: 6),
      padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 2),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.15),
        borderRadius: BorderRadius.circular(4),
      ),
      child: Text(
        text,
        style:
            TextStyle(color: color, fontSize: 11, fontWeight: FontWeight.w600),
      ),
    );

class _ProcessList extends StatelessWidget {
  final AgyWsClient client;
  const _ProcessList({required this.client});

  Future<void> _confirmKill(BuildContext context, ProcEntry p) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        backgroundColor: AppColors.sheet,
        title: Text('¿Terminar PID ${p.pid}?', style: sheetTitleStyle),
        content: Text(
          '${p.cmd}\n\nTambién se terminan sus procesos hijos.',
          style: const TextStyle(color: AppColors.textMuted, fontSize: 13),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: const Text('Cancelar'),
          ),
          TextButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: const Text('Terminar',
                style: TextStyle(color: AppColors.danger)),
          ),
        ],
      ),
    );
    if (ok == true) client.killProcess(p.pid);
  }

  @override
  Widget build(BuildContext context) {
    final live = client.processes.where((p) => !p.ended).toList();
    final ended = client.processes.where((p) => p.ended).toList();
    if (live.isEmpty && ended.isEmpty) {
      return _empty('Ningún proceso de AGY o Claude corriendo ahora.\n'
          'Aparecen los de la app y los de las sesiones abiertas en la PC.');
    }
    return ListView(
      padding: const EdgeInsets.all(12),
      children: [
        if (live.isEmpty) _sectionNote('Nada corriendo ahora.'),
        for (final p in live) _tile(context, p),
        if (ended.isNotEmpty) ...[
          _sectionHeader('Terminados', 'se quitan solos a los 2 min'),
          for (final p in ended) _tile(context, p),
        ],
      ],
    );
  }

  Widget _tile(BuildContext context, ProcEntry p) {
    final engineColor =
        p.engine == 'claude' ? AppColors.accent : AppColors.info;
    return Opacity(
      opacity: p.ended ? 0.55 : 1,
      child: Container(
        margin: const EdgeInsets.only(bottom: 8),
        padding: const EdgeInsets.fromLTRB(12, 10, 4, 10),
        decoration: BoxDecoration(
          color: AppColors.card,
          borderRadius: BorderRadius.circular(8),
          border: Border.all(
            color: p.orphan
                ? AppColors.warning.withValues(alpha: 0.5)
                : AppColors.divider,
          ),
        ),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      _tag(p.engine.toUpperCase(), engineColor),
                      if (p.source == 'pc') _tag('PC', AppColors.violet),
                      if (p.root) _tag('CLI', AppColors.textMuted),
                      if (p.orphan && !p.ended)
                        _tag('SIGUE VIVO', AppColors.warning),
                      if (p.ended) _tag('TERMINÓ', AppColors.textMuted),
                      Text(
                        'PID ${p.pid}',
                        style: const TextStyle(
                            color: AppColors.textFaint, fontSize: 11),
                      ),
                    ],
                  ),
                  const SizedBox(height: 6),
                  Text(
                    p.cmd,
                    maxLines: 3,
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(
                      color: AppColors.text,
                      fontSize: 12.5,
                      fontFamily: 'monospace',
                      height: 1.35,
                    ),
                  ),
                  const SizedBox(height: 6),
                  Text(
                    p.ended
                        ? 'Duró ${_formatElapsed(p.elapsedSeconds)} · terminó hace ${_formatElapsed(p.endedAgoSeconds)}'
                        : 'CPU ${p.cpu.toStringAsFixed(1)}% · ${p.rssMb.toStringAsFixed(1)} MB · ${_formatElapsed(p.elapsedSeconds)}',
                    style: const TextStyle(
                        color: AppColors.textMuted, fontSize: 11.5),
                  ),
                ],
              ),
            ),
            if (!p.ended)
              IconButton(
                tooltip: 'Terminar proceso',
                onPressed: () => _confirmKill(context, p),
                icon: const Icon(Icons.stop_circle_outlined,
                    color: AppColors.danger),
              )
            else
              const SizedBox(width: 12),
          ],
        ),
      ),
    );
  }
}

Widget _sectionHeader(String title, String note) => Padding(
      padding: const EdgeInsets.fromLTRB(4, 12, 4, 8),
      child: Row(
        children: [
          Text(
            title.toUpperCase(),
            style: const TextStyle(
                color: AppColors.textMuted,
                fontSize: 11,
                fontWeight: FontWeight.w700,
                letterSpacing: 0.6),
          ),
          const SizedBox(width: 8),
          Text(note,
              style: const TextStyle(color: AppColors.textFaint, fontSize: 11)),
        ],
      ),
    );

Widget _sectionNote(String text) => Padding(
      padding: const EdgeInsets.fromLTRB(4, 4, 4, 8),
      child: Text(text,
          style: const TextStyle(color: AppColors.textMuted, fontSize: 12.5)),
    );

class _ScheduleList extends StatelessWidget {
  final AgyWsClient client;
  const _ScheduleList({required this.client});

  @override
  Widget build(BuildContext context) {
    final jobs = client.schedules;
    if (jobs.isEmpty) {
      return _empty('Sin tareas programadas.\n'
          'Pídele a AGY o Claude desde la app algo como "sube un commit cada 30 min": '
          'lo programan con agente-bot programar y sale aquí. También salen las que '
          'programa una sesión de Claude en la PC.');
    }
    return ListView.separated(
      padding: const EdgeInsets.all(12),
      itemCount: jobs.length,
      separatorBuilder: (_, __) => const SizedBox(height: 10),
      itemBuilder: (ctx, i) => _ScheduleCard(
        job: jobs[i],
        onCancel: () => _confirmCancel(ctx, jobs[i]),
      ),
    );
  }

  Future<void> _confirmCancel(BuildContext context, ScheduleJob j) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        backgroundColor: AppColors.sheet,
        title: const Text('¿Cancelar la tarea?', style: sheetTitleStyle),
        content: Text(
          '${j.human}\n\n${j.prompt}',
          maxLines: 8,
          overflow: TextOverflow.ellipsis,
          style: const TextStyle(color: AppColors.textMuted, fontSize: 13),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: const Text('No'),
          ),
          TextButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: const Text('Cancelar tarea',
                style: TextStyle(color: AppColors.danger)),
          ),
        ],
      ),
    );
    if (ok == true && !client.cancelSchedule(j.id) && context.mounted) {
      ScaffoldMessenger.maybeOf(context)?.showSnackBar(
        const SnackBar(content: Text('Sin conexión con la PC')),
      );
    }
  }
}

class _ScheduleCard extends StatelessWidget {
  final ScheduleJob job;
  final VoidCallback onCancel;
  const _ScheduleCard({required this.job, required this.onCancel});

  static const _shownFires = 6;

  @override
  Widget build(BuildContext context) {
    final j = job;
    final fires = j.fires.length > _shownFires
        ? j.fires.sublist(j.fires.length - _shownFires)
        : j.fires;
    final hidden = j.fires.length - fires.length;
    final next = j.upcoming.isNotEmpty ? j.upcoming.first : null;
    return Opacity(
      opacity: j.ended ? 0.6 : 1,
      child: Container(
        padding: const EdgeInsets.fromLTRB(12, 10, 12, 6),
        decoration: BoxDecoration(
          color: AppColors.card,
          borderRadius: BorderRadius.circular(8),
          border: Border.all(
              color: j.ended
                  ? AppColors.divider
                  : AppColors.accent.withValues(alpha: 0.4)),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                _tag(j.engine.toUpperCase(),
                    j.engine == 'claude' ? AppColors.accent : AppColors.info),
                switch (j.source) {
                  'bot' => j.sessionId.isNotEmpty
                      ? _tag('DESDE APP', AppColors.info)
                      : _tag('DESDE PC', AppColors.violet),
                  'script' => _tag('SCRIPT', AppColors.warning),
                  _ => _tag('CRON SESIÓN', AppColors.violet),
                },
                if (j.running) _tag('CORRIENDO', AppColors.warning),
                j.ended
                    ? _tag('TERMINADA', AppColors.textMuted)
                    : _tag(j.recurring ? 'RECURRENTE' : 'UNA VEZ',
                        AppColors.success),
                Expanded(
                  child: Text(
                    j.project,
                    overflow: TextOverflow.ellipsis,
                    style: const TextStyle(
                        color: AppColors.text,
                        fontSize: 13,
                        fontWeight: FontWeight.w600),
                  ),
                ),
                if (next != null)
                  Text(
                    _relative(next),
                    style: const TextStyle(
                        color: AppColors.accent,
                        fontSize: 12,
                        fontWeight: FontWeight.w600),
                  ),
              ],
            ),
            const SizedBox(height: 6),
            Text(
              j.source == 'bot' || j.cron.isEmpty
                  ? j.human
                  : '${j.human.isNotEmpty ? j.human : 'Cron'} · ${j.cron}',
              style: const TextStyle(
                  color: AppColors.textMuted,
                  fontSize: 11.5,
                  fontFamily: 'monospace'),
            ),
            const SizedBox(height: 4),
            Text(
              j.prompt,
              maxLines: 3,
              overflow: TextOverflow.ellipsis,
              style: const TextStyle(
                  color: AppColors.text, fontSize: 12.5, height: 1.35),
            ),
            const SizedBox(height: 10),
            if (hidden > 0)
              _TimelineRow(
                dot: _Dot.none,
                time: '',
                text: '$hidden corridas anteriores',
                faint: true,
              ),
            if (fires.isEmpty && !j.ended)
              const _TimelineRow(
                  dot: _Dot.none,
                  time: '',
                  text: 'Aún no corre ninguna vez',
                  faint: true),
            for (var i = 0; i < fires.length; i++)
              _TimelineRow(
                dot: j.running && i == fires.length - 1 ? _Dot.next : _Dot.done,
                time: _clockTime(fires[i].at),
                text: fires[i].result.isNotEmpty
                    ? fires[i].result
                    : (j.running && i == fires.length - 1
                        ? 'Corriendo ahora…'
                        : 'Corrió'),
              ),
            if (j.ended)
              _TimelineRow(
                dot: _Dot.end,
                time: _clockTime(j.endedAt!),
                text: 'Terminada · se quita sola a los 30 min',
                faint: true,
                last: true,
              )
            else
              for (var i = 0; i < j.upcoming.length; i++)
                _TimelineRow(
                  dot: i == 0 ? _Dot.next : _Dot.future,
                  time: _clockTime(j.upcoming[i]),
                  text: i == 0
                      ? 'Próxima · ${_relative(j.upcoming[i])}${j.source == 'claude-session' ? ' (aprox.)' : ''}'
                      : 'Programada',
                  faint: i > 0,
                  last: i == j.upcoming.length - 1,
                ),
            if (j.cancelable)
              Align(
                alignment: Alignment.centerRight,
                child: TextButton.icon(
                  onPressed: onCancel,
                  icon: const Icon(Icons.cancel_outlined, size: 18),
                  label: const Text('Cancelar'),
                  style: TextButton.styleFrom(
                    foregroundColor: AppColors.danger,
                    minimumSize: const Size(48, 40),
                  ),
                ),
              ),
          ],
        ),
      ),
    );
  }
}

enum _Dot { done, next, future, end, none }

class _TimelineRow extends StatelessWidget {
  final _Dot dot;
  final String time;
  final String text;
  final bool faint;
  final bool last;
  const _TimelineRow({
    required this.dot,
    required this.time,
    required this.text,
    this.faint = false,
    this.last = false,
  });

  @override
  Widget build(BuildContext context) {
    final (Color color, bool filled) = switch (dot) {
      _Dot.done => (AppColors.success, true),
      _Dot.next => (AppColors.accent, true),
      _Dot.future => (AppColors.textFaint, false),
      _Dot.end => (AppColors.textMuted, true),
      _Dot.none => (AppColors.border, false),
    };
    return IntrinsicHeight(
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          SizedBox(
            width: 18,
            child: Column(
              children: [
                const SizedBox(height: 3),
                Container(
                  width: 10,
                  height: 10,
                  decoration: BoxDecoration(
                    shape: BoxShape.circle,
                    color: filled ? color : Colors.transparent,
                    border: Border.all(color: color, width: 1.5),
                  ),
                ),
                if (!last)
                  Expanded(
                      child: Container(width: 1.5, color: AppColors.border)),
              ],
            ),
          ),
          const SizedBox(width: 6),
          SizedBox(
            width: time.length > 5 ? 78 : 42,
            child: Text(
              time,
              style: const TextStyle(
                  color: AppColors.textMuted,
                  fontSize: 11.5,
                  fontFamily: 'monospace'),
            ),
          ),
          Expanded(
            child: Padding(
              padding: const EdgeInsets.only(bottom: 10),
              child: Text(
                text,
                maxLines: 4,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  color: faint ? AppColors.textMuted : AppColors.text,
                  fontSize: 12,
                  height: 1.35,
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

class _ToolLogList extends StatelessWidget {
  final List<ToolLogEntry> logs;
  const _ToolLogList({required this.logs});

  @override
  Widget build(BuildContext context) {
    if (logs.isEmpty) {
      return _empty(
          'Sin herramientas registradas aún. Aparecen en cuanto AGY o Claude ejecutan algo.');
    }
    final items = logs.reversed.toList();
    return ListView.separated(
      padding: const EdgeInsets.all(12),
      itemCount: items.length,
      separatorBuilder: (_, __) => const SizedBox(height: 8),
      itemBuilder: (_, i) => _ToolLogTile(entry: items[i]),
    );
  }
}

class _ToolLogTile extends StatelessWidget {
  final ToolLogEntry entry;
  const _ToolLogTile({required this.entry});

  @override
  Widget build(BuildContext context) {
    final e = entry;
    final (IconData icon, Color color) = switch (e.status) {
      'running' => (Icons.hourglass_top, AppColors.warning),
      'error' => (Icons.error_outline, AppColors.danger),
      'done' => (Icons.check_circle_outline, AppColors.success),
      _ => (Icons.info_outline, AppColors.textMuted),
    };
    final engineColor =
        e.engine == 'claude' ? AppColors.accent : AppColors.info;
    final time = TimeOfDay.fromDateTime(e.receivedAt).format(context);
    return Container(
      margin: EdgeInsets.only(left: e.parent.isNotEmpty ? 16 : 0),
      decoration: BoxDecoration(
        color: AppColors.card,
        borderRadius: BorderRadius.circular(8),
        border: Border.all(color: AppColors.divider),
      ),
      child: Theme(
        data: Theme.of(context).copyWith(dividerColor: Colors.transparent),
        child: ExpansionTile(
          tilePadding: const EdgeInsets.symmetric(horizontal: 12),
          childrenPadding: const EdgeInsets.fromLTRB(12, 0, 12, 12),
          leading: Icon(icon, color: color, size: 20),
          iconColor: AppColors.textMuted,
          collapsedIconColor: AppColors.textMuted,
          title: Row(
            children: [
              _tag(e.engine.toUpperCase(), engineColor),
              if (e.parent.isNotEmpty) _tag('SUBAGENTE', AppColors.violet),
              if (e.background) _tag('2º PLANO', AppColors.warning),
              Expanded(
                child: Text(
                  e.tool,
                  overflow: TextOverflow.ellipsis,
                  style: const TextStyle(
                      color: AppColors.text,
                      fontSize: 13,
                      fontWeight: FontWeight.w600),
                ),
              ),
            ],
          ),
          subtitle: Text(
            e.input.isNotEmpty ? '$time · ${e.input.split('\n').last}' : time,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: const TextStyle(
                color: AppColors.textMuted,
                fontSize: 11.5,
                fontFamily: 'monospace'),
          ),
          children: [
            if (e.input.isNotEmpty) _block('Entrada', e.input),
            if (e.output.isNotEmpty) _block('Salida', e.output),
          ],
        ),
      ),
    );
  }

  Widget _block(String label, String text) => Builder(
        builder: (ctx) => Container(
          width: double.infinity,
          margin: const EdgeInsets.only(top: 8),
          padding: const EdgeInsets.all(10),
          decoration: BoxDecoration(
            color: AppColors.sheetDeep,
            borderRadius: BorderRadius.circular(6),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Expanded(
                    child: Text(label,
                        style: const TextStyle(
                            color: AppColors.textFaint, fontSize: 11)),
                  ),
                  InkWell(
                    onTap: () {
                      Clipboard.setData(ClipboardData(text: text));
                      ScaffoldMessenger.maybeOf(ctx)?.showSnackBar(
                        const SnackBar(content: Text('Copiado')),
                      );
                    },
                    child: const Padding(
                      padding: EdgeInsets.all(4),
                      child: Icon(Icons.copy,
                          size: 14, color: AppColors.textMuted),
                    ),
                  ),
                ],
              ),
              const SizedBox(height: 4),
              SelectableText(
                text,
                style: const TextStyle(
                  color: AppColors.text,
                  fontSize: 12,
                  fontFamily: 'monospace',
                  height: 1.35,
                ),
              ),
            ],
          ),
        ),
      );
}
