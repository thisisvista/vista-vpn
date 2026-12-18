import 'dart:async';

import 'package:flutter/material.dart';

import '../core/core_controller.dart';
import '../core/models.dart';

enum _UsagePeriod { today, week, month, all }

/// Persistent daily traffic history, with expandable VPN and direct details.
class DataUsageView extends StatefulWidget {
  const DataUsageView({super.key, required this.core});
  final CoreController core;

  @override
  State<DataUsageView> createState() => _DataUsageViewState();
}

class _DataUsageViewState extends State<DataUsageView> {
  static const _daysPerPage = 10;
  DataUsageHistory? _history;
  Object? _error;
  Timer? _timer;
  bool _resetting = false;
  _UsagePeriod _period = _UsagePeriod.all;
  int _page = 0;

  bool get _fa => Localizations.localeOf(context).languageCode == 'fa';

  @override
  void initState() {
    super.initState();
    _load();
    _timer = Timer.periodic(const Duration(seconds: 5), (_) => _load());
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  Future<void> _load() async {
    try {
      final result = await widget.core.call((api) => api.usage());
      if (mounted) setState(() { _history = result; _error = null; });
    } catch (e) {
      if (mounted) setState(() => _error = e);
    }
  }

  List<TrafficUsageDay> _filteredDays(List<TrafficUsageDay> days) {
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day);
    final start = switch (_period) {
      _UsagePeriod.today => today,
      _UsagePeriod.week => today.subtract(const Duration(days: 6)),
      _UsagePeriod.month => today.subtract(const Duration(days: 29)),
      _UsagePeriod.all => null,
    };
    if (start == null) {
      return days;
    }
    return days.where((day) {
      final date = DateTime.tryParse(day.date);
      return date != null && !date.isBefore(start) && !date.isAfter(today);
    }).toList();
  }

  String _periodLabel(_UsagePeriod period) => switch (period) {
    _UsagePeriod.today => _fa ? 'امروز' : 'Today',
    _UsagePeriod.week => _fa ? '۷ روز' : '7 days',
    _UsagePeriod.month => _fa ? '۳۰ روز' : '30 days',
    _UsagePeriod.all => _fa ? 'همه' : 'All',
  };

  String get _totalLabel => switch (_period) {
    _UsagePeriod.today => _fa ? 'مصرف امروز' : 'Today',
    _UsagePeriod.week => _fa ? 'مصرف ۷ روز' : 'Last 7 days',
    _UsagePeriod.month => _fa ? 'مصرف ۳۰ روز' : 'Last 30 days',
    _UsagePeriod.all => _fa ? 'کل مصرف ثبت‌شده' : 'Recorded traffic',
  };

  String _bytes(int n) {
    if (n < 1024) return '$n B';
    const units = ['KB', 'MB', 'GB', 'TB'];
    var value = n.toDouble();
    var i = -1;
    do {
      value /= 1024;
      i++;
    } while (value >= 1024 && i < units.length - 1);
    return '${value.toStringAsFixed(value >= 100 ? 0 : 1)} ${units[i]}';
  }

  Future<void> _reset() async {
    final yes = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(_fa ? 'پاک کردن تاریخچه مصرف؟' : 'Reset usage history?'),
        content: Text(_fa
            ? 'تمام روزهای ثبت‌شده پاک می‌شوند. شمارش مصرف از همین لحظه ادامه پیدا می‌کند.'
            : 'All recorded days will be cleared. Traffic counting continues from this moment.'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: Text(_fa ? 'انصراف' : 'Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: Text(_fa ? 'پاک کردن' : 'Reset'),
          ),
        ],
      ),
    );
    if (yes != true || !mounted) {
      return;
    }
    setState(() => _resetting = true);
    try {
      final result = await widget.core.call((api) => api.resetUsage());
      if (mounted) {
        setState(() {
          _history = result;
          _error = null;
          _page = 0;
        });
      }
    } catch (e) {
      if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          SnackBar(content: Text(e.toString())),
        );
      }
    } finally {
      if (mounted) setState(() => _resetting = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final history = _history;
    final allDays = history?.days ?? const <TrafficUsageDay>[];
    final days = _filteredDays(allDays);
    final pages = (days.length + _daysPerPage - 1) ~/ _daysPerPage;
    final page = pages == 0 ? 0 : _page.clamp(0, pages - 1).toInt();
    final visible = days.skip(page * _daysPerPage).take(_daysPerPage).toList();
    final vpnUp = days.fold<int>(0, (v, d) => v + d.vpn.up);
    final vpnDown = days.fold<int>(0, (v, d) => v + d.vpn.down);
    final directUp = days.fold<int>(0, (v, d) => v + d.direct.up);
    final directDown = days.fold<int>(0, (v, d) => v + d.direct.down);
    final down = vpnDown + directDown;
    final up = vpnUp + directUp;
    final theme = Theme.of(context);
    final muted = theme.colorScheme.onSurfaceVariant;

    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Card(
          margin: EdgeInsets.zero,
          child: Padding(
            padding: const EdgeInsets.fromLTRB(16, 14, 16, 16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Wrap(
                  alignment: WrapAlignment.spaceBetween,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  spacing: 10,
                  runSpacing: 8,
                  children: [
                    Text(_totalLabel, style: theme.textTheme.titleMedium?.copyWith(
                      fontWeight: FontWeight.w700,
                    )),
                    SegmentedButton<_UsagePeriod>(
                      showSelectedIcon: false,
                      style: const ButtonStyle(
                        visualDensity: VisualDensity.compact,
                        tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                      ),
                      segments: [
                        for (final period in _UsagePeriod.values)
                          ButtonSegment(value: period, label: Text(_periodLabel(period))),
                      ],
                      selected: {_period},
                      onSelectionChanged: (v) => setState(() {
                        _period = v.first;
                        _page = 0;
                      }),
                    ),
                  ],
                ),
                const SizedBox(height: 16),
                Row(
                  children: [
                    Expanded(child: _BigFigure(
                      icon: Icons.arrow_downward_rounded,
                      label: _fa ? 'دریافت' : 'Download',
                      value: _bytes(down),
                      color: theme.colorScheme.primary,
                    )),
                    const SizedBox(width: 10),
                    Expanded(child: _BigFigure(
                      icon: Icons.arrow_upward_rounded,
                      label: _fa ? 'ارسال' : 'Upload',
                      value: _bytes(up),
                      color: theme.colorScheme.secondary,
                    )),
                  ],
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 14),
        if (_error != null && history == null)
          Card(child: Padding(
            padding: const EdgeInsets.all(16),
            child: Text(_error.toString()),
          ))
        else if (history == null)
          const Center(child: Padding(
            padding: EdgeInsets.all(24),
            child: CircularProgressIndicator(),
          ))
        else if (allDays.isEmpty)
          Card(child: Padding(
            padding: const EdgeInsets.all(16),
            child: Text(_fa ? 'هنوز مصرفی ثبت نشده است.' : 'No traffic recorded yet.'),
          ))
        else if (days.isEmpty)
          Card(child: Padding(
            padding: const EdgeInsets.all(16),
            child: Text(_fa ? 'در این بازه مصرفی ثبت نشده است.' : 'No traffic in this period.'),
          ))
        else
          Card(
            margin: EdgeInsets.zero,
            clipBehavior: Clip.antiAlias,
            child: LayoutBuilder(
              builder: (context, box) {
                final narrow = box.maxWidth < 390;
                final figureWidth = narrow ? 62.0 : 76.0;
                final totalWidth = narrow ? 76.0 : 88.0;
                const arrowWidth = 26.0;
                final columns = _UsageColumns(figureWidth, totalWidth, arrowWidth);
                return Column(
                  children: [
                    _UsageHeader(columns: columns, fa: _fa),
                    for (final day in visible) ...[
                      const Divider(height: 1),
                      _UsageDayRow(
                        key: ValueKey(day.date),
                        day: day,
                        columns: columns,
                        fa: _fa,
                        bytes: _bytes,
                      ),
                    ],
                  ],
                );
              },
            ),
          ),
        if (pages > 1)
          Padding(
            padding: const EdgeInsets.only(top: 6),
            child: Row(
              mainAxisAlignment: MainAxisAlignment.center,
              children: [
                IconButton(
                  tooltip: _fa ? 'جدیدتر' : 'Newer',
                  icon: const Icon(Icons.chevron_left_rounded),
                  onPressed: page > 0 ? () => setState(() => _page = page - 1) : null,
                ),
                const SizedBox(width: 8),
                Text(_fa ? '${page + 1} از $pages' : '${page + 1} / $pages',
                  style: theme.textTheme.bodySmall?.copyWith(color: muted)),
                const SizedBox(width: 8),
                IconButton(
                  tooltip: _fa ? 'قدیمی‌تر' : 'Older',
                  icon: const Icon(Icons.chevron_right_rounded),
                  onPressed: page < pages - 1 ? () => setState(() => _page = page + 1) : null,
                ),
              ],
            ),
          ),
        const SizedBox(height: 10),
        Align(
          alignment: AlignmentDirectional.centerEnd,
          child: OutlinedButton.icon(
            onPressed: _resetting || history == null ? null : _reset,
            icon: const Icon(Icons.restart_alt_rounded, size: 18),
            label: Text(_fa ? 'پاک کردن تاریخچه' : 'Reset history'),
          ),
        ),
      ],
    );
  }
}

class _UsageColumns {
  const _UsageColumns(this.figure, this.total, this.arrow);
  final double figure;
  final double total;
  final double arrow;
}

class _UsageHeader extends StatelessWidget {
  const _UsageHeader({required this.columns, required this.fa});
  final _UsageColumns columns;
  final bool fa;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final style = theme.textTheme.labelSmall?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
      fontWeight: FontWeight.w600,
    );
    Widget label(IconData icon, String text, double width) => SizedBox(
      width: width,
      child: Row(
        mainAxisAlignment: MainAxisAlignment.end,
        children: [
          Icon(icon, size: 12, color: theme.colorScheme.onSurfaceVariant),
          const SizedBox(width: 2),
          Flexible(child: Text(text, style: style, overflow: TextOverflow.ellipsis)),
        ],
      ),
    );
    return Container(
      color: theme.colorScheme.onSurface.withValues(alpha: 0.035),
      padding: const EdgeInsetsDirectional.fromSTEB(12, 10, 6, 10),
      child: Row(
        children: [
          const Spacer(),
          label(Icons.arrow_downward_rounded, fa ? 'دریافت' : 'Down', columns.figure),
          label(Icons.arrow_upward_rounded, fa ? 'ارسال' : 'Up', columns.figure),
          label(Icons.layers_outlined, fa ? 'مجموع' : 'Total', columns.total),
          SizedBox(width: columns.arrow),
        ],
      ),
    );
  }
}

class _UsageDayRow extends StatefulWidget {
  const _UsageDayRow({
    super.key,
    required this.day,
    required this.columns,
    required this.fa,
    required this.bytes,
  });

  final TrafficUsageDay day;
  final _UsageColumns columns;
  final bool fa;
  final String Function(int) bytes;

  @override
  State<_UsageDayRow> createState() => _UsageDayRowState();
}

class _UsageDayRowState extends State<_UsageDayRow> {
  bool _open = false;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final muted = theme.colorScheme.onSurfaceVariant;
    final day = widget.day;
    final down = day.vpn.down + day.direct.down;
    final up = day.vpn.up + day.direct.up;
    final total = down + up;
    final strong = theme.textTheme.bodyMedium?.copyWith(fontWeight: FontWeight.w600);
    final small = theme.textTheme.bodySmall?.copyWith(color: muted);
    final c = widget.columns;

    Widget figure(int value, TextStyle? style, [double? width]) => SizedBox(
      width: width ?? c.figure,
      child: Text(
        widget.bytes(value),
        textAlign: TextAlign.end,
        overflow: TextOverflow.ellipsis,
        style: style,
      ),
    );

    Widget part(IconData icon, String label, TrafficUsageBytes bytes) => Padding(
      padding: const EdgeInsets.only(top: 8),
      child: Row(
        children: [
          const SizedBox(width: 3),
          Icon(icon, size: 14, color: muted),
          const SizedBox(width: 7),
          Expanded(child: Text(label, style: small)),
          figure(bytes.down, small),
          figure(bytes.up, small),
          figure(bytes.down + bytes.up, small, c.total),
          SizedBox(width: c.arrow),
        ],
      ),
    );

    return InkWell(
      onTap: () => setState(() => _open = !_open),
      child: Padding(
        padding: const EdgeInsetsDirectional.fromSTEB(12, 11, 6, 11),
        child: Column(
          children: [
            Row(
              children: [
                Expanded(child: Text(_dayName(day.date, widget.fa), style: strong)),
                figure(down, theme.textTheme.bodyMedium),
                figure(up, theme.textTheme.bodyMedium),
                SizedBox(
                  width: c.total,
                  child: Align(
                    alignment: AlignmentDirectional.centerEnd,
                    child: FittedBox(
                      fit: BoxFit.scaleDown,
                      child: Container(
                        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
                        decoration: BoxDecoration(
                          color: theme.colorScheme.primary.withValues(
                            alpha: theme.brightness == Brightness.dark ? 0.22 : 0.11,
                          ),
                          borderRadius: BorderRadius.circular(20),
                        ),
                        child: Text(widget.bytes(total), style: strong),
                      ),
                    ),
                  ),
                ),
                SizedBox(
                  width: c.arrow,
                  child: AnimatedRotation(
                    turns: _open ? 0.5 : 0,
                    duration: const Duration(milliseconds: 180),
                    child: Icon(Icons.expand_more_rounded, size: 20, color: muted),
                  ),
                ),
              ],
            ),
            AnimatedSize(
              duration: const Duration(milliseconds: 180),
              curve: Curves.easeInOut,
              alignment: Alignment.topCenter,
              child: _open
                  ? Column(
                      children: [
                        part(Icons.vpn_lock_outlined, 'VPN', day.vpn),
                        part(Icons.alt_route_rounded, widget.fa ? 'مستقیم' : 'Direct', day.direct),
                      ],
                    )
                  : const SizedBox(width: double.infinity),
            ),
          ],
        ),
      ),
    );
  }

  String _dayName(String value, bool fa) {
    final date = DateTime.tryParse(value);
    if (date == null) {
      return value;
    }
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day);
    final day = DateTime(date.year, date.month, date.day);
    final ago = today.difference(day).inDays;
    if (ago == 0) {
      return fa ? 'امروز' : 'Today';
    }
    if (ago == 1) {
      return fa ? 'دیروز' : 'Yesterday';
    }
    return value;
  }
}

class _BigFigure extends StatelessWidget {
  const _BigFigure({
    required this.icon,
    required this.label,
    required this.value,
    required this.color,
  });

  final IconData icon;
  final String label;
  final String value;
  final Color color;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 10),
      decoration: BoxDecoration(
        color: color.withValues(alpha: theme.brightness == Brightness.dark ? 0.14 : 0.08),
        borderRadius: BorderRadius.circular(14),
        border: Border.all(color: color.withValues(alpha: 0.2)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Icon(icon, size: 15, color: color),
              const SizedBox(width: 4),
              Flexible(child: Text(label, overflow: TextOverflow.ellipsis,
                style: theme.textTheme.labelMedium?.copyWith(
                  color: theme.colorScheme.onSurfaceVariant,
                ))),
            ],
          ),
          const SizedBox(height: 5),
          FittedBox(
            fit: BoxFit.scaleDown,
            alignment: AlignmentDirectional.centerStart,
            child: Text(value, style: theme.textTheme.titleLarge?.copyWith(
              fontWeight: FontWeight.w700,
            )),
          ),
        ],
      ),
    );
  }
}
