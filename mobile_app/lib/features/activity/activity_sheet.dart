import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../../models/agent_event.dart';
import '../../services/ws_client.dart';
import '../../theme/app_colors.dart';

/// Live view of what AGY and Claude run on the PC: OS processes (including the
/// ones left running in background) and every tool call with its output.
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
          length: 2,
          child: ListenableBuilder(
            listenable: client,
            builder: (ctx, _) => Column(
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
                  tabs: [
                    Tab(text: 'Procesos (${client.processes.length})'),
                    Tab(text: 'Herramientas (${client.toolLogs.length})'),
                  ],
                ),
                const Divider(color: AppColors.divider, height: 1),
                Expanded(
                  child: TabBarView(
                    children: [
                      _ProcessList(client: client),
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
    style: TextStyle(color: color, fontSize: 11, fontWeight: FontWeight.w600),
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
            child: const Text('Terminar', style: TextStyle(color: AppColors.danger)),
          ),
        ],
      ),
    );
    if (ok == true) client.killProcess(p.pid);
  }

  @override
  Widget build(BuildContext context) {
    final procs = client.processes;
    if (procs.isEmpty) {
      return _empty('Ningún proceso de AGY o Claude corriendo ahora.');
    }
    return ListView.separated(
      padding: const EdgeInsets.all(12),
      itemCount: procs.length,
      separatorBuilder: (_, __) => const SizedBox(height: 8),
      itemBuilder: (ctx, i) {
        final p = procs[i];
        final engineColor = p.engine == 'claude' ? AppColors.accent : AppColors.info;
        return Container(
          padding: const EdgeInsets.fromLTRB(12, 10, 4, 10),
          decoration: BoxDecoration(
            color: AppColors.card,
            borderRadius: BorderRadius.circular(8),
            border: Border.all(
              color: p.orphan ? AppColors.warning.withValues(alpha: 0.5) : AppColors.divider,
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
                        if (p.root) _tag('CLI', AppColors.textMuted),
                        if (p.orphan) _tag('SIGUE VIVO', AppColors.warning),
                        Text(
                          'PID ${p.pid}',
                          style: const TextStyle(color: AppColors.textFaint, fontSize: 11),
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
                      'CPU ${p.cpu.toStringAsFixed(1)}% · ${p.rssMb.toStringAsFixed(1)} MB · ${_formatElapsed(p.elapsedSeconds)}',
                      style: const TextStyle(color: AppColors.textMuted, fontSize: 11.5),
                    ),
                  ],
                ),
              ),
              IconButton(
                tooltip: 'Terminar proceso',
                onPressed: () => _confirmKill(ctx, p),
                icon: const Icon(Icons.stop_circle_outlined, color: AppColors.danger),
              ),
            ],
          ),
        );
      },
    );
  }
}

class _ToolLogList extends StatelessWidget {
  final List<ToolLogEntry> logs;
  const _ToolLogList({required this.logs});

  @override
  Widget build(BuildContext context) {
    if (logs.isEmpty) {
      return _empty('Sin herramientas registradas aún. Aparecen en cuanto AGY o Claude ejecutan algo.');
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
    final engineColor = e.engine == 'claude' ? AppColors.accent : AppColors.info;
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
                  style: const TextStyle(color: AppColors.text, fontSize: 13, fontWeight: FontWeight.w600),
                ),
              ),
            ],
          ),
          subtitle: Text(
            e.input.isNotEmpty ? '$time · ${e.input.split('\n').last}' : time,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: const TextStyle(color: AppColors.textMuted, fontSize: 11.5, fontFamily: 'monospace'),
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
                child: Text(label, style: const TextStyle(color: AppColors.textFaint, fontSize: 11)),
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
                  child: Icon(Icons.copy, size: 14, color: AppColors.textMuted),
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
