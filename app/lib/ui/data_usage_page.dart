import 'package:flutter/material.dart';

import '../core/data_usage.dart';

class DataUsagePage extends StatefulWidget {
  const DataUsagePage({super.key, required this.tracker});

  final DataUsageTracker tracker;

  @override
  State<DataUsagePage> createState() => _DataUsagePageState();
}

class _DataUsagePageState extends State<DataUsagePage> {
  int _range = 0;

  bool get _fa => Localizations.localeOf(context).languageCode == 'fa';
  int? get _days => switch (_range) { 0 => 1, 1 => 7, 2 => 30, _ => null };

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: widget.tracker,
    builder: (context, _) {
      final totals = widget.tracker.totals(days: _days);
      final days = widget.tracker.daysFor(days: _days);
      final theme = Theme.of(context);
      final muted = theme.colorScheme.onSurfaceVariant;
      final maxDay = days.fold<int>(0, (m, d) => d.total > m ? d.total : m);
      return Scaffold(
        appBar: AppBar(
          title: Text(_fa ? 'مصرف اینترنت' : 'Data Usage'),
          actions: [
            IconButton(
              tooltip: _fa ? 'پاک کردن تاریخچه' : 'Clear history',
              icon: const Icon(Icons.delete_outline_rounded),
              onPressed: () => _confirmClear(context),
            ),
          ],
        ),
        body: ListView(
          padding: const EdgeInsets.all(16),
          children: [
            SegmentedButton<int>(
              segments: [
                ButtonSegment(value: 0, label: Text(_fa ? 'امروز' : 'Today')),
                ButtonSegment(value: 1, label: Text(_fa ? '۷ روز' : '7 days')),
                ButtonSegment(value: 2, label: Text(_fa ? '۳۰ روز' : '30 days')),
                ButtonSegment(value: 3, label: Text(_fa ? 'همه' : 'All')),
              ],
              selected: {_range},
              onSelectionChanged: (v) => setState(() => _range = v.first),
              showSelectedIcon: false,
            ),
            const SizedBox(height: 18),
            _UsageCard(
              title: _fa ? 'مجموع مصرف' : 'Total usage',
              value: formatUsageBytes(totals.total),
              child: Row(
                children: [
                  Expanded(
                    child: _Metric(
                      title: _fa ? 'دانلود' : 'Downloaded',
                      value: formatUsageBytes(totals.vpnDown + totals.directDown),
                      icon: Icons.south_rounded,
                    ),
                  ),
                  Expanded(
                    child: _Metric(
                      title: _fa ? 'آپلود' : 'Uploaded',
                      value: formatUsageBytes(totals.vpnUp + totals.directUp),
                      icon: Icons.north_rounded,
                    ),
                  ),
                ],
              ),
            ),
            const SizedBox(height: 12),
            Row(
              children: [
                Expanded(
                  child: _UsageCard(
                    title: _fa ? 'از طریق VPN' : 'Through VPN',
                    value: formatUsageBytes(totals.vpn),
                    child: _DirectionTotals(
                      up: totals.vpnUp,
                      down: totals.vpnDown,
                      fa: _fa,
                    ),
                  ),
                ),
                const SizedBox(width: 10),
                Expanded(
                  child: _UsageCard(
                    title: _fa ? 'اتصال مستقیم' : 'Direct',
                    value: formatUsageBytes(totals.direct),
                    child: _DirectionTotals(
                      up: totals.directUp,
                      down: totals.directDown,
                      fa: _fa,
                    ),
                  ),
                ),
              ],
            ),
            const SizedBox(height: 22),
            Text(
              _fa ? 'جزئیات روزانه' : 'Daily details',
              style: theme.textTheme.titleMedium?.copyWith(
                fontWeight: FontWeight.w700,
              ),
            ),
            const SizedBox(height: 8),
            if (days.isEmpty)
              Padding(
                padding: const EdgeInsets.symmetric(vertical: 28),
                child: Center(
                  child: Text(
                    _fa ? 'هنوز آماری ثبت نشده' : 'No usage recorded yet',
                    style: theme.textTheme.bodyMedium?.copyWith(color: muted),
                  ),
                ),
              )
            else
              for (final day in days)
                Padding(
                  padding: const EdgeInsets.symmetric(vertical: 9),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Row(
                        children: [
                          Expanded(child: Text(_dateLabel(day.date))),
                          Text(
                            formatUsageBytes(day.total),
                            style: theme.textTheme.labelLarge?.copyWith(
                              fontWeight: FontWeight.w700,
                            ),
                          ),
                        ],
                      ),
                      const SizedBox(height: 6),
                      ClipRRect(
                        borderRadius: BorderRadius.circular(5),
                        child: SizedBox(
                          height: 5,
                          child: Row(
                            children: [
                              Expanded(
                                flex: day.vpn == 0 ? 0 : day.vpn,
                                child: Container(color: theme.colorScheme.primary),
                              ),
                              Expanded(
                                flex: day.direct == 0 ? 0 : day.direct,
                                child: Container(color: muted.withValues(alpha: 0.55)),
                              ),
                              if (day.total == 0)
                                Expanded(child: Container(color: muted.withValues(alpha: 0.15))),
                            ],
                          ),
                        ),
                      ),
                    ],
                  ),
                ),
            const SizedBox(height: 12),
            Text(
              _fa
                  ? 'آمار بر اساس ترافیکی است که از مسیرهای VPN و Direct در Vista عبور کرده است.'
                  : 'Usage is measured from traffic routed through Vista VPN and Direct paths.',
              style: theme.textTheme.bodySmall?.copyWith(color: muted),
            ),
          ],
        ),
      );
    },
  );

  String _dateLabel(String value) {
    final date = DateTime.tryParse(value);
    if (date == null) return value;
    return '${date.year}/${date.month.toString().padLeft(2, '0')}/'
        '${date.day.toString().padLeft(2, '0')}';
  }

  Future<void> _confirmClear(BuildContext context) async {
    final yes = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: Text(_fa ? 'پاک کردن تاریخچه؟' : 'Clear usage history?'),
        content: Text(
          _fa
              ? 'تمام آمار ذخیره‌شده مصرف اینترنت پاک می‌شود.'
              : 'All saved data usage history will be deleted.',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: Text(_fa ? 'لغو' : 'Cancel'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: Text(_fa ? 'پاک کن' : 'Clear'),
          ),
        ],
      ),
    );
    if (yes == true) await widget.tracker.clear();
  }
}

class DataUsageHomeStrip extends StatelessWidget {
  const DataUsageHomeStrip({
    super.key,
    required this.tracker,
  });

  final DataUsageTracker tracker;

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: tracker,
    builder: (context, _) {
      final total = tracker.totals(days: 1);
      final fa = Localizations.localeOf(context).languageCode == 'fa';
      final theme = Theme.of(context);
      final vpn = total.vpn;
      final direct = total.direct;
      return Material(
        color: theme.colorScheme.surfaceContainerHighest.withValues(alpha: 0.42),
        borderRadius: BorderRadius.circular(12),
        child: InkWell(
          borderRadius: BorderRadius.circular(12),
          onTap: () => Navigator.of(context).push(
            MaterialPageRoute(
              builder: (_) => DataUsagePage(tracker: tracker),
            ),
          ),
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 9),
            child: Column(
              children: [
                Row(
                  children: [
                    Icon(Icons.data_usage_rounded,
                        size: 15, color: theme.colorScheme.primary),
                    const SizedBox(width: 7),
                    Text(
                      fa ? 'مصرف امروز' : 'Today',
                      style: theme.textTheme.labelMedium,
                    ),
                    const Spacer(),
                    Text(
                      formatUsageBytes(total.total),
                      style: theme.textTheme.labelLarge?.copyWith(
                        fontWeight: FontWeight.w700,
                      ),
                    ),
                    const SizedBox(width: 4),
                    Icon(Icons.chevron_right_rounded,
                        size: 16, color: theme.colorScheme.onSurfaceVariant),
                  ],
                ),
                const SizedBox(height: 7),
                ClipRRect(
                  borderRadius: BorderRadius.circular(4),
                  child: SizedBox(
                    height: 3,
                    child: Row(
                      children: [
                        if (vpn > 0)
                          Expanded(
                            flex: vpn,
                            child: Container(color: theme.colorScheme.primary),
                          ),
                        if (direct > 0)
                          Expanded(
                            flex: direct,
                            child: Container(
                              color: theme.colorScheme.onSurfaceVariant.withValues(alpha: 0.55),
                            ),
                          ),
                        if (total.total == 0)
                          Expanded(
                            child: Container(
                              color: theme.colorScheme.onSurfaceVariant.withValues(alpha: 0.16),
                            ),
                          ),
                      ],
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      );
    },
  );
}

class _UsageCard extends StatelessWidget {
  const _UsageCard({
    required this.title,
    required this.value,
    required this.child,
  });

  final String title;
  final String value;
  final Widget child;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Container(
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        color: theme.colorScheme.surfaceContainerHighest.withValues(alpha: 0.42),
        borderRadius: BorderRadius.circular(16),
        border: Border.all(color: theme.dividerColor.withValues(alpha: 0.25)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(title, style: theme.textTheme.labelMedium),
          const SizedBox(height: 5),
          Text(
            value,
            style: theme.textTheme.titleLarge?.copyWith(
              fontWeight: FontWeight.w800,
            ),
          ),
          const SizedBox(height: 12),
          child,
        ],
      ),
    );
  }
}

class _Metric extends StatelessWidget {
  const _Metric({required this.title, required this.value, required this.icon});
  final String title, value;
  final IconData icon;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Icon(icon, size: 15, color: theme.colorScheme.onSurfaceVariant),
        const SizedBox(height: 3),
        Text(title, style: theme.textTheme.labelSmall),
        Text(value, style: theme.textTheme.labelLarge),
      ],
    );
  }
}

class _DirectionTotals extends StatelessWidget {
  const _DirectionTotals({
    required this.up,
    required this.down,
    required this.fa,
  });
  final int up, down;
  final bool fa;

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.start,
    children: [
      Text('${fa ? 'دانلود' : 'Down'}  ${formatUsageBytes(down)}',
          style: Theme.of(context).textTheme.labelSmall),
      const SizedBox(height: 3),
      Text('${fa ? 'آپلود' : 'Up'}  ${formatUsageBytes(up)}',
          style: Theme.of(context).textTheme.labelSmall),
    ],
  );
}

String formatUsageBytes(int bytes) {
  if (bytes < 1024) return '$bytes B';
  const units = ['KB', 'MB', 'GB', 'TB'];
  var value = bytes / 1024;
  var index = 0;
  while (value >= 1024 && index < units.length - 1) {
    value /= 1024;
    index++;
  }
  return '${value.toStringAsFixed(value >= 100 ? 0 : 1)} ${units[index]}';
}
