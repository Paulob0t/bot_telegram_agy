import 'package:flutter/material.dart';

import '../models/agent_event.dart';
import '../services/ws_client.dart';
import '../theme/app_colors.dart';

/// Shows the oldest question a Claude session of the PC is waiting on, with its
/// options, a free answer and a button to leave it to the terminal.
class QuestionRequestCard extends StatelessWidget {
  final AgyWsClient client;

  const QuestionRequestCard({super.key, required this.client});

  @override
  Widget build(BuildContext context) {
    final pending = client.pendingQuestions;
    if (pending.isEmpty) return const SizedBox.shrink();
    final req = pending.first;
    return _QuestionForm(
      key: ValueKey(req.id),
      client: client,
      req: req,
      queued: pending.length - 1,
    );
  }
}

class _QuestionForm extends StatefulWidget {
  final AgyWsClient client;
  final QuestionRequest req;
  final int queued;

  const _QuestionForm({
    super.key,
    required this.client,
    required this.req,
    required this.queued,
  });

  @override
  State<_QuestionForm> createState() => _QuestionFormState();
}

class _QuestionFormState extends State<_QuestionForm> {
  // Per question: the chosen option labels and the free answer.
  late final List<Set<String>> _chosen = [
    for (final _ in widget.req.questions) <String>{},
  ];
  late final List<TextEditingController> _other = [
    for (final _ in widget.req.questions) TextEditingController(),
  ];

  @override
  void dispose() {
    for (final c in _other) {
      c.dispose();
    }
    super.dispose();
  }

  String _answerFor(int i) {
    final other = _other[i].text.trim();
    final picked = widget.req.questions[i].options
        .map((o) => o.label)
        .where(_chosen[i].contains)
        .toList();
    if (other.isNotEmpty) picked.add(other);
    return picked.join(', ');
  }

  bool get _complete {
    for (var i = 0; i < widget.req.questions.length; i++) {
      if (_answerFor(i).isEmpty) return false;
    }
    return true;
  }

  void _toggle(int i, String label) {
    setState(() {
      final q = widget.req.questions[i];
      if (q.multiSelect) {
        if (!_chosen[i].remove(label)) _chosen[i].add(label);
      } else {
        _chosen[i]
          ..clear()
          ..add(label);
        _other[i].clear();
      }
    });
  }

  void _send(Map<String, String>? answers) {
    if (!widget.client.respondQuestion(widget.req.id, answers)) {
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(
          content: Text('Sin conexión con la PC; no se envió la respuesta'),
        ),
      );
    }
  }

  @override
  Widget build(BuildContext context) {
    final req = widget.req;
    final where = req.workspace.isEmpty ? '' : ' · ${req.workspace}';
    final more = widget.queued > 0 ? ' (+${widget.queued} en cola)' : '';
    return Container(
      width: double.infinity,
      margin: const EdgeInsets.fromLTRB(12, 4, 12, 6),
      padding: const EdgeInsets.fromLTRB(12, 10, 12, 8),
      constraints: BoxConstraints(
        maxHeight: MediaQuery.of(context).size.height * 0.6,
      ),
      decoration: BoxDecoration(
        color: const Color(0xFF1E1A2B),
        borderRadius: BorderRadius.circular(10),
        border: Border.all(color: AppColors.violet),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Text(
            'Claude te pregunta$where$more',
            style: const TextStyle(
              color: AppColors.text,
              fontSize: 13,
              fontWeight: FontWeight.w600,
            ),
          ),
          Flexible(
            child: SingleChildScrollView(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  for (var i = 0; i < req.questions.length; i++)
                    _question(i, req.questions[i]),
                ],
              ),
            ),
          ),
          const SizedBox(height: 4),
          Row(
            mainAxisAlignment: MainAxisAlignment.end,
            children: [
              TextButton(
                onPressed: () => _send(null),
                style: TextButton.styleFrom(
                  foregroundColor: AppColors.textMuted,
                  minimumSize: const Size(48, 44),
                ),
                child: const Text('Contestar en la PC'),
              ),
              const SizedBox(width: 8),
              FilledButton(
                onPressed: _complete
                    ? () => _send({
                          for (var i = 0; i < req.questions.length; i++)
                            req.questions[i].question: _answerFor(i),
                        })
                    : null,
                style: FilledButton.styleFrom(
                  backgroundColor: AppColors.violet,
                  minimumSize: const Size(48, 44),
                ),
                child: const Text('Enviar'),
              ),
            ],
          ),
        ],
      ),
    );
  }

  Widget _question(int i, AskQuestion q) {
    final selected = q.options.where((o) => _chosen[i].contains(o.label));
    return Padding(
      padding: const EdgeInsets.only(top: 10),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          if (q.header.isNotEmpty)
            Text(
              q.header.toUpperCase(),
              style: const TextStyle(
                color: AppColors.violet,
                fontSize: 11,
                fontWeight: FontWeight.w700,
                letterSpacing: 0.6,
              ),
            ),
          const SizedBox(height: 2),
          Text(
            q.multiSelect ? '${q.question} (puedes elegir varias)' : q.question,
            style: const TextStyle(
                color: AppColors.text, fontSize: 13.5, height: 1.35),
          ),
          const SizedBox(height: 8),
          Wrap(
            spacing: 6,
            runSpacing: 6,
            children: [
              for (final o in q.options)
                ChoiceChip(
                  label: Text(o.label),
                  selected: _chosen[i].contains(o.label),
                  onSelected: (_) => _toggle(i, o.label),
                  selectedColor: AppColors.violet.withValues(alpha: 0.35),
                  backgroundColor: AppColors.card,
                  labelStyle:
                      const TextStyle(color: AppColors.text, fontSize: 12.5),
                  side: const BorderSide(color: AppColors.border),
                  showCheckmark: q.multiSelect,
                ),
            ],
          ),
          for (final o in selected)
            if (o.description.isNotEmpty)
              Padding(
                padding: const EdgeInsets.only(top: 6),
                child: Text(
                  '${o.label}: ${o.description}',
                  style: const TextStyle(
                      color: AppColors.textMuted, fontSize: 12, height: 1.35),
                ),
              ),
          const SizedBox(height: 8),
          TextField(
            controller: _other[i],
            onChanged: (_) => setState(() {
              if (!q.multiSelect && _other[i].text.trim().isNotEmpty) {
                _chosen[i].clear();
              }
            }),
            minLines: 1,
            maxLines: 3,
            style: const TextStyle(color: AppColors.text, fontSize: 13),
            decoration: InputDecoration(
              isDense: true,
              hintText: 'Otra respuesta…',
              hintStyle:
                  const TextStyle(color: AppColors.textFaint, fontSize: 13),
              filled: true,
              fillColor: AppColors.card,
              border: OutlineInputBorder(
                borderRadius: BorderRadius.circular(8),
                borderSide: const BorderSide(color: AppColors.border),
              ),
              enabledBorder: OutlineInputBorder(
                borderRadius: BorderRadius.circular(8),
                borderSide: const BorderSide(color: AppColors.border),
              ),
            ),
          ),
        ],
      ),
    );
  }
}
