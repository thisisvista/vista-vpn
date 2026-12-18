import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../core/core_api.dart';
import '../core/core_controller.dart';
import '../core/models.dart';
import 'format.dart';
import 'widgets.dart';

/// A live, WARP-only view of the core log. Aether diagnostics are written
/// into the regular log hub, so this page filters the same stream rather
/// than starting or controlling another engine process.
class WarpLogsPage extends StatefulWidget {
  const WarpLogsPage({super.key, required this.core});

  final CoreController core;

  @override
  State<WarpLogsPage> createState() => _WarpLogsPageState();
}

class _WarpLogsPageState extends State<WarpLogsPage> {
  static const _maxEntries = 2000;
  final _entries = <LogEntry>[];
  final _scroll = ScrollController();
  Timer? _timer;
  int _after = 0;
  bool _reading = false;
  bool _follow = true;
  bool? _verbose;
  String _minimumLevel = 'DEBUG';

  static const _levels = ['DEBUG', 'INFO', 'WARN', 'ERROR'];

  @override
  void initState() {
    super.initState();
    _after = widget.core.logsClearedAfter;
    _readVerbose();
    _read();
    _timer = Timer.periodic(const Duration(seconds: 1), (_) => _read());
  }

  @override
  void dispose() {
    _timer?.cancel();
    _scroll.dispose();
    super.dispose();
  }

  Future<void> _readVerbose() async {
    try {
      final config = await widget.core.settings();
      final logging = config['logging'];
      if (mounted) {
        setState(() => _verbose = logging is Map<String, Object?>
            ? logging['verbose'] == true
            : false);
      }
    } on Exception {
      // Keep the control hidden if settings are unavailable.
    }
  }

  Future<void> _setVerbose(bool on) async {
    final ok = await runShowingErrors(
      context,
      () => widget.core.editSettings((config) {
        final logging = config['logging'];
        if (logging is Map<String, Object?>) {
          logging['verbose'] = on;
        } else {
          config['logging'] = <String, Object?>{'verbose': on};
        }
      }),
    );
    if (ok && mounted) setState(() => _verbose = on);
  }

  bool _isWarp(LogEntry entry) {
    final message = entry.message.toLowerCase();
    return message.contains('aether') || message.contains('warp');
  }

  Future<void> _read() async {
    if (_reading) return;
    _reading = true;
    try {
      final more = await widget.core.call((api) => api.logs(_after));
      if (!mounted || more.isEmpty) return;
      final cleared = widget.core.logsClearedAt;
      setState(() {
        for (final entry in more) {
          if (_isWarp(entry) &&
              (cleared == null ||
                  entry.time == null ||
                  entry.time!.isAfter(cleared))) {
            _entries.add(entry);
          }
        }
        _after = more.last.id;
        if (_entries.length > _maxEntries) {
          _entries.removeRange(0, _entries.length - _maxEntries);
        }
      });
      if (_follow) {
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (_scroll.hasClients) {
            _scroll.jumpTo(_scroll.position.maxScrollExtent);
          }
        });
      }
    } on CoreApiException {
      // Retry on the next poll; the main shell reports core availability.
    } on CoreUnavailable {
      // Retry on the next poll; the main shell reports core availability.
    } finally {
      _reading = false;
    }
  }

  List<LogEntry> get _visible {
    final minimum = _levels.indexOf(_minimumLevel);
    return [
      for (final entry in _entries)
        if (_levels.indexOf(entry.level) >= minimum) entry,
    ];
  }

  String _format(LogEntry entry) {
    final time = entry.time;
    final stamp = time == null
        ? ''
        : '${formatTime(time)}:${time.second.toString().padLeft(2, '0')}  ';
    return '$stamp${entry.level.padRight(5)}  ${entry.message}';
  }

  @override
  Widget build(BuildContext context) {
    final fa = Localizations.localeOf(context).languageCode == 'fa';
    final theme = Theme.of(context);
    final visible = _visible;
    return Scaffold(
      appBar: AppBar(
        title: Text(fa ? 'لاگ WARP' : 'WARP logs'),
        actions: [
          IconButton(
            tooltip: fa ? 'کپی لاگ‌ها' : 'Copy logs',
            icon: const Icon(Icons.copy_rounded),
            onPressed: visible.isEmpty
                ? null
                : () {
                    Clipboard.setData(
                      ClipboardData(text: visible.map(_format).join('\n')),
                    );
                    ScaffoldMessenger.of(context).showSnackBar(
                      SnackBar(
                        content: Text(fa ? 'لاگ‌ها کپی شدند.' : 'Logs copied.'),
                      ),
                    );
                  },
          ),
          IconButton(
            tooltip: fa ? 'پاک کردن نمایش' : 'Clear view',
            icon: const Icon(Icons.delete_sweep_outlined),
            onPressed: () => setState(() => _entries.clear()),
          ),
        ],
      ),
      body: SafeArea(
        child: Padding(
          padding: pagePadding(context),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Text(
                fa
                    ? 'گزارش زندهٔ موتور WARP و Aether؛ فقط پیام‌های مرتبط نمایش داده می‌شوند.'
                    : 'Live WARP and Aether diagnostics. Only related messages are shown.',
                style: theme.textTheme.bodySmall,
              ),
              const SizedBox(height: 12),
              Wrap(
                spacing: 8,
                runSpacing: 8,
                crossAxisAlignment: WrapCrossAlignment.center,
                children: [
                  SegmentedButton<String>(
                    showSelectedIcon: false,
                    segments: [
                      for (final level in _levels)
                        ButtonSegment(
                          value: level,
                          label: Text(level == 'DEBUG' ? 'ALL' : level),
                        ),
                    ],
                    selected: {_minimumLevel},
                    onSelectionChanged: (value) =>
                        setState(() => _minimumLevel = value.first),
                  ),
                  FilterChip(
                    label: Text(fa ? 'دنبال‌کردن زنده' : 'Live follow'),
                    selected: _follow,
                    onSelected: (value) => setState(() => _follow = value),
                  ),
                  if (_verbose case final verbose?)
                    FilterChip(
                      label: Text(fa ? 'لاگ جزئیات موتور' : 'Detailed engine logs'),
                      selected: verbose,
                      onSelected: _setVerbose,
                    ),
                ],
              ),
              const SizedBox(height: 12),
              Expanded(
                child: Card(
                  margin: EdgeInsets.zero,
                  clipBehavior: Clip.antiAlias,
                  child: visible.isEmpty
                      ? Center(
                          child: Padding(
                            padding: const EdgeInsets.all(24),
                            child: Text(
                              fa
                                  ? 'هنوز لاگ WARP ثبت نشده. هنگام شروع یا تلاش مجدد WARP، پیام‌ها اینجا ظاهر می‌شوند.'
                                  : 'No WARP logs yet. Messages appear here when WARP starts or retries.',
                              textAlign: TextAlign.center,
                            ),
                          ),
                        )
                      : SelectionArea(
                          child: ListView.builder(
                            controller: _scroll,
                            padding: const EdgeInsets.all(12),
                            itemCount: visible.length,
                            itemBuilder: (context, index) {
                              final entry = visible[index];
                              final color = switch (entry.level) {
                                'ERROR' => theme.colorScheme.error,
                                'WARN' => theme.colorScheme.tertiary,
                                'DEBUG' => theme.colorScheme.onSurfaceVariant,
                                _ => theme.colorScheme.primary,
                              };
                              return Padding(
                                padding: const EdgeInsets.only(bottom: 5),
                                child: Directionality(
                                  textDirection: TextDirection.ltr,
                                  child: Text.rich(
                                    TextSpan(
                                      style: const TextStyle(
                                        fontFamily: 'monospace',
                                        fontSize: 12,
                                        height: 1.4,
                                      ),
                                      children: [
                                        if (entry.time != null)
                                          TextSpan(
                                            text:
                                                '${formatTime(entry.time!)}:${entry.time!.second.toString().padLeft(2, '0')}  ',
                                            style: TextStyle(
                                              color: theme.colorScheme
                                                  .onSurfaceVariant,
                                            ),
                                          ),
                                        TextSpan(
                                          text: '${entry.level.padRight(5)}  ',
                                          style: TextStyle(
                                            color: color,
                                            fontWeight: FontWeight.bold,
                                          ),
                                        ),
                                        TextSpan(text: entry.message),
                                      ],
                                    ),
                                  ),
                                ),
                              );
                            },
                          ),
                        ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}
