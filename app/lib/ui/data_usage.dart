import 'dart:async';

import 'package:flutter/material.dart';

import '../core/core_controller.dart';
import '../core/models.dart';

enum _UsagePeriod { today, week, month, all }

/// Persistent daily traffic history, split into VPN and direct routing.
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
    if (start == null) return days;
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
    if (yes != true || !mounted) return;
    setState(() => _resetting = true);
    try {
      final result = await widget.core.call((api) => api.resetUsage());
      if (mounted) setState(() { _history = result; _error = null; _page = 0; });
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

  @override
  Widget build(BuildContext context) {
    final history = _history;
    final allDays = history?.days ?? const <TrafficUsageDay>[];
    final days = _filteredDays(allDays);
    final pages = (days.length + _daysPerPage - 1) ~/ _daysPerPage;
    final visibleDays = days
        .skip(_page * _daysPerPage)
        .take(_daysPerPage);
    final vpnUp = days.fold<int>(0, (v, d) => v + d.vpn.up);
    final vpnDown = days.fold<int>(0, (v, d) => v + d.vpn.down);
    final directUp = days.fold<int>(0, (v, d) => v + d.direct.up);
    final directDown = days.fold<int>(0, (v, d) => v + d.direct.down);
    final total = vpnUp + vpnDown + directUp + directDown;
    final theme = Theme.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        Card(
          child: Padding(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(_totalLabel, style: theme.textTheme.titleMedium),
                const SizedBox(height: 8),
                Text(_bytes(total), style: theme.textTheme.headlineMedium),
                const SizedBox(height: 12),
                Row(
                  children: [
                    Expanded(child: _totalPart('VPN', vpnDown, vpnUp)),
                    const SizedBox(width: 12),
                    Expanded(child: _totalPart(
                        _fa ? 'مستقیم' : 'Direct', directDown, directUp)),
                  ],
                ),
              ],
            ),
          ),
        ),
        const SizedBox(height: 12),
        SegmentedButton<_UsagePeriod>(
          segments: [
            for (final period in _UsagePeriod.values)
              ButtonSegment(
                value: period,
                label: Text(_periodLabel(period)),
              ),
          ],
          selected: {_period},
          showSelectedIcon: false,
          onSelectionChanged: (selected) {
            setState(() { _period = selected.first; _page = 0; });
          },
        ),
        const SizedBox(height: 12),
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
          ...visibleDays.map((day) => Card(
            child: Padding(
              padding: const EdgeInsets.all(14),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(day.date, style: theme.textTheme.titleSmall),
                  const SizedBox(height: 8),
                  _dayLine('VPN', day.vpn),
                  const SizedBox(height: 5),
                  _dayLine(_fa ? 'مستقیم' : 'Direct', day.direct),
                ],
              ),
            ),
          )),
        if (pages > 1)
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 4),
            child: Row(
              mainAxisAlignment: MainAxisAlignment.spaceBetween,
              children: [
                TextButton.icon(
                  onPressed: _page > 0 ? () => setState(() => _page--) : null,
                  icon: const Icon(Icons.chevron_left_rounded),
                  label: Text(_fa ? 'جدیدتر' : 'Newer'),
                ),
                Text('${_page + 1} / $pages'),
                TextButton.icon(
                  onPressed: _page + 1 < pages
                      ? () => setState(() => _page++)
                      : null,
                  icon: const Icon(Icons.chevron_right_rounded),
                  label: Text(_fa ? 'قدیمی‌تر' : 'Older'),
                ),
              ],
            ),
          ),
        const SizedBox(height: 8),
        Align(
          alignment: AlignmentDirectional.centerEnd,
          child: OutlinedButton.icon(
            onPressed: _resetting || history == null ? null : _reset,
            icon: const Icon(Icons.restart_alt_rounded),
            label: Text(_fa ? 'پاک کردن تاریخچه' : 'Reset history'),
          ),
        ),
      ],
    );
  }

  Widget _totalPart(String label, int down, int up) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      Text(label, style: const TextStyle(fontWeight: FontWeight.w600)),
      Text('${_fa ? 'دریافت: ' : 'Down: '}${_bytes(down)}'),
      Text('${_fa ? 'ارسال: ' : 'Up: '}${_bytes(up)}'),
    ],
  );

  Widget _dayLine(String label, TrafficUsageBytes bytes) => Row(
    children: [
      Expanded(child: Text(label)),
      Text('${_fa ? 'دریافت ' : 'Down '}${_bytes(bytes.down)}  ·  ${_fa ? 'ارسال ' : 'Up '}${_bytes(bytes.up)}'),
    ],
  );
}
