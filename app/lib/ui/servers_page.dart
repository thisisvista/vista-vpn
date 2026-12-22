import 'dart:async';

import 'package:flutter/material.dart';

import '../app_settings.dart';
import '../core/core_api.dart';
import '../core/core_controller.dart';
import '../core/models.dart';
import '../l10n/app_localizations.dart';
import 'format.dart';
import 'browser_signin.dart';
import 'widgets.dart';

/// The server list, one choice in one list: Recommended and Fastest, which
/// the app picks, then the locations with their real delay. A tap on a row
/// chooses it (`proxy.country`: empty for Mozilla's recommended location,
/// `fastest` for the lowest real delay, otherwise a country).
class ServersPage extends StatefulWidget {
  const ServersPage({super.key, required this.core, required this.settings});

  final CoreController core;
  final AppSettings settings;

  @override
  State<ServersPage> createState() => _ServersPageState();
}

/// How old measured delays are before the page measures them again when
/// it opens.
const _pingStale = Duration(minutes: 10);

const _warpChoice = 'warp';

WarpTest? _lastWarpTest;
DateTime? _lastWarpAt;

class _ServersPageState extends State<ServersPage> {
  List<Location>? _locations;
  DateTime? _pingedAt;
  bool _pingedThroughWarp = false;
  bool _retriedThroughWarp = false;
  String _country = '';
  bool _testing = false;
  bool _warpTesting = false;

  StreamSubscription<PingEvent>? _run;
  int _runId = 0;
  Set<String> _pending = {};
  int _done = 0;
  int _total = 0;

  /// The choice being saved ('' recommended, 'fastest', or a code).
  String? _busy;
  String? _summary;

  CoreController get _core => widget.core;

  /// No account yet: the delays cannot be measured (Mozilla's servers
  /// answer only an account's pass), so the page says to add one instead.
  bool get _noAccounts => _core.status?.totalAccounts == 0;

  /// The Aether engine is packaged in this build, even while WARP is Off.
  bool get _warpAvailable => _core.status?.warpAvailable ?? false;
  bool get _warpOnly => _core.status?.warp?.only ?? false;
  bool get _warpActive =>
      (_core.status?.proxyOn ?? false) &&
      (_core.status?.warp?.active ?? false) &&
      (_core.status?.warp?.ready ?? false);

  bool get _noneAnswered {
    final measured = [
      for (final loc in _locations ?? const <Location>[])
        if (loc.answered || loc.pingError.isNotEmpty) loc,
    ];
    return measured.isNotEmpty && !measured.any((loc) => loc.answered);
  }

  @override
  void initState() {
    super.initState();
    _core.addListener(_againThroughWarp);
    _load();
  }

  @override
  void dispose() {
    _core.removeListener(_againThroughWarp);
    _run?.cancel();
    super.dispose();
  }

  void _againThroughWarp() {
    if (!mounted ||
        _testing ||
        _retriedThroughWarp ||
        _pingedThroughWarp ||
        !_warpActive ||
        !_noneAnswered) {
      return;
    }
    _retriedThroughWarp = true;
    unawaited(_test());
  }

  Future<void> _load() async {
    try {
      final list = await _core.call((api) => api.locations());
      final config = await _core.settings();
      if (!mounted) return;
      setState(() {
        _locations = list.locations;
        _pingedAt = list.pingedAt;
        _pingedThroughWarp = list.pingedThroughWarp;
        final liveSelection = _core.status?.selection ?? '';
        if (liveSelection.isNotEmpty) {
          _country = liveSelection;
        } else if (config['proxy'] case {'country': final String country}) {
          _country = country;
        }
      });
      // Delays measured a while ago, or never: measured again at once (the
      // core does it also while the proxy is off).
      final at = _pingedAt;
      if (!_noAccounts &&
          (at == null || DateTime.now().difference(at) > _pingStale)) {
        unawaited(_test());
      } else {
        _againThroughWarp();
      }
      final warpAt = _lastWarpAt;
      if (_warpAvailable &&
          _warpActive &&
          (warpAt == null || DateTime.now().difference(warpAt) > _pingStale)) {
        unawaited(_testWarp());
      }
    } on CoreApiException catch (e) {
      if (mounted) showError(context, e.message);
    } on CoreUnavailable {
      // The shell shows it.
    }
  }

  Future<void> _choose(String country) async {
    final isWarp = country == _warpChoice;
    if (_busy != null ||
        (isWarp
            ? (_warpOnly || _country.toLowerCase() == _warpChoice)
            : _country.toLowerCase() == country.toLowerCase())) {
      return;
    }
    setState(() => _busy = country);
    final ok = await runShowingErrors(
      context,
      () => _core.setLocation(country),
    );
    if (!mounted) return;
    setState(() {
      _busy = null;
      if (ok) _country = country;
    });
  }

  Future<void> _testWarp() async {
    if (_warpTesting || !_warpAvailable || !_warpActive) return;
    if (mounted) setState(() => _warpTesting = true);
    try {
      _lastWarpTest = await _core.call((api) => api.warpTest());
      _lastWarpAt = DateTime.now();
    } on CoreApiException catch (e) {
      _lastWarpTest = WarpTest.fromJson({'error': e.message});
      _lastWarpAt = DateTime.now();
    } on CoreUnavailable {
      // The shell shows the problem; do not turn an unknown result into success.
    }
    if (mounted) setState(() => _warpTesting = false);
  }

  Future<void> _test({bool fresh = false}) async {
    if (fresh && _warpAvailable && _warpActive) unawaited(_testWarp());
    final l = AppLocalizations.of(context);
    final codes = [
      for (final loc in _locations ?? const <Location>[]) loc.code,
    ];
    final id = ++_runId;
    await _run?.cancel();
    if (!mounted) return;
    setState(() {
      _testing = true;
      _summary = null;
      _pending = codes.toSet();
      _done = 0;
      _total = 0;
    });
    try {
      final events = await _core.call(
        (api) async => api.pingLocationsLive(codes, fresh: fresh),
      );
      if (!mounted || id != _runId) return;
      _run = events.listen(
        (event) {
          if (!mounted || id != _runId) return;
          setState(() => _apply(l, event));
        },
        onError: (Object error) {
          if (!mounted || id != _runId) return;
          setState(_finish);
          showError(
            context,
            error is CoreUnavailable
                ? describeProblem(l, error)
                : l.delayTestFailed,
          );
        },
        onDone: () {
          if (id == _runId) _run = null;
          if (mounted && id == _runId && _testing) setState(_finish);
        },
      );
    } on CoreApiException {
      if (!mounted || id != _runId) return;
      setState(_finish);
      showError(context, l.delayTestFailed);
    } on CoreUnavailable catch (e) {
      if (!mounted || id != _runId) return;
      setState(_finish);
      showError(context, describeProblem(l, e));
    }
  }

  void _apply(AppLocalizations l, PingEvent event) {
    switch (event.type) {
      case 'start':
        _pending = event.codes.toSet();
        _total = event.codes.length;
        _done = 0;
      case 'location':
        final loc = event.location;
        if (loc == null) return;
        _replace({loc.code: loc});
        _pending = {..._pending}..remove(loc.code);
        _done++;
      case 'result':
        final result = event.result;
        if (result == null) return;
        _replace({for (final loc in result.locations) loc.code: loc});
        _pingedAt = result.pingedAt ?? DateTime.now();
        _pingedThroughWarp = result.pingedThroughWarp;
        final answered = result.locations.where((loc) => loc.answered).length;
        _summary = l.delaySummary(answered, result.locations.length);
        _finish();
      case 'error':
        _finish();
        showError(context, l.delayTestFailed);
    }
  }

  void _replace(Map<String, Location> tested) {
    _locations = [
      for (final loc in _locations ?? const <Location>[])
        tested[loc.code] ?? loc,
    ];
  }

  void _finish() {
    _testing = false;
    _pending = {};
  }

  void _stop() {
    _runId++;
    unawaited(_run?.cancel());
    _run = null;
    setState(_finish);
  }

  /// Every country, without Mozilla's recommended location (the choice
  /// above), fastest first, then by name in the app's language.
  List<Location> _countries(AppLocalizations l) {
    final list = [
      for (final loc in _locations ?? const <Location>[])
        if (!isRecommendedPlace(loc.code)) loc,
      if (_warpAvailable) _warpLocation(),
    ];
    list.sort((a, b) {
      final da = a.answered ? a.pingMs : 1 << 30;
      final db = b.answered ? b.pingMs : 1 << 30;
      if (da != db) return da.compareTo(db);
      return nameSortKey(
        l.localeName,
        locationName(l, a.code, a.name),
      ).compareTo(nameSortKey(l.localeName, locationName(l, b.code, b.name)));
    });
    return list;
  }

  Location _warpLocation() {
    final test = _warpActive ? _lastWarpTest : null;
    return Location.fromJson({
      'code': _warpChoice,
      'name': 'WARP',
      'ping_ms': test != null && test.ok ? test.ms : 0,
      'ping_error': test != null && !test.ok ? 'failed' : '',
    });
  }

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final muted = theme.textTheme.bodySmall?.copyWith(
      color: theme.colorScheme.onSurfaceVariant,
    );
    final chosen = _warpOnly ? _warpChoice : _country.toLowerCase();
    final countries = _countries(l);
    final recommended = (_locations ?? const <Location>[])
        .where((loc) => isRecommendedPlace(loc.code))
        .firstOrNull;
    final delayLine =
        _summary ??
        (_pingedAt == null ? null : l.testedAgo(formatAgo(l, _pingedAt!)));
    final noAccounts = _noAccounts;
    return ListView(
      padding: pagePadding(context),
      children: [
        PageTitle(l.navServers),
        if (noAccounts) ...[
          NoAccountsPanel(
            onAdd: () => startAddAccount(context, _core, widget.settings),
          ),
          const SizedBox(height: 12),
        ],
        _SectionHeader(title: l.autoSection),
        Row(
          children: [
            Expanded(
              child: _AutoModeCard(
                title: l.modeRecommended,
                subtitle: l.modeRecommendedHint,
                icon: Icons.auto_awesome_rounded,
                tint: const Color(0xFFEDE5FF),
                ink: const Color(0xFF6941A5),
                selected: chosen == '',
                busy: _busy == '',
                delay: recommended == null
                    ? null
                    : _Delay(location: recommended, testing: _testing),
                onTap: () => _choose(''),
              ),
            ),
            const SizedBox(width: 10),
            Expanded(
              child: _AutoModeCard(
                title: l.modeFastest,
                subtitle: l.modeFastestHint,
                icon: Icons.bolt_rounded,
                tint: const Color(0xFFE1F7EA),
                ink: const Color(0xFF18794E),
                selected: chosen == 'fastest',
                busy: _busy == 'fastest',
                onTap: () => _choose('fastest'),
              ),
            ),
          ],
        ),
const SizedBox(height: 20),
        _SectionHeader(
          title: l.locationsSection,
          action: TextButton.icon(
            onPressed: _testing
                ? _stop
                : _locations != null && !noAccounts
                ? () => _test(fresh: true)
                : null,
            icon: _testing
                ? const Icon(Icons.stop_rounded, size: 18)
                : const Icon(Icons.speed_rounded, size: 18),
            label: Text(_testing ? l.stopDelayTest : l.testDelay),
          ),
        ),
        if (_testing)
          Padding(
            padding: const EdgeInsetsDirectional.fromSTEB(4, 0, 4, 10),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  _total == 0 ? l.testingDelay : l.delayProgress(_done, _total),
                  style: muted,
                ),
                const SizedBox(height: 6),
                LinearProgressIndicator(
                  value: _total == 0 ? null : _done / _total,
                  borderRadius: BorderRadius.circular(999),
                ),
              ],
            ),
          )
        else if (delayLine != null)
          Padding(
            padding: const EdgeInsetsDirectional.fromSTEB(4, 0, 4, 8),
            child: Text(delayLine, style: muted),
          ),
        if (_locations == null)
          const Padding(
            padding: EdgeInsets.all(24),
            child: Center(child: CircularProgressIndicator()),
          )
        else if (countries.isEmpty)
          Panel(child: Text(l.noServers, style: muted))
        else
          _ChoiceCard(
            children: [
              for (final loc in countries)
                if (loc.code == _warpChoice)
                  _ChoiceRow(
                    leading: const CountryFlag(code: warpPlace, width: 36),
                    title: 'WARP',
                    delay: _Delay(location: loc, testing: _warpTesting),
                    selected: chosen == _warpChoice,
                    busy: _busy == _warpChoice,
                    onTap: () => _choose(_warpChoice),
                  )
                else
                  _ChoiceRow(
                    leading: CountryFlag(code: loc.code, width: 36),
                    title: locationName(l, loc.code, loc.name),
                    subtitle: _subtitle(loc),
                    delay: _Delay(location: loc, testing: _pending.contains(loc.code)),
                    selected: chosen == loc.code.toLowerCase(),
                    busy: _busy?.toLowerCase() == loc.code.toLowerCase(),
                    onTap: () => _choose(loc.code),
                  ),
            ],
          ),
      ],
    );
  }

  /// A location's second line: its city when it says more than the
  /// country.
  String? _subtitle(Location loc) {
    final parts = <String>[];
    if (loc.city.isNotEmpty && loc.city != loc.name) parts.add(loc.city);
    if (loc.cached) parts.add(AppLocalizations.of(context).cachedPing);
    return parts.isEmpty ? null : parts.join(' · ');
  }
}

class _SectionHeader extends StatelessWidget {
  const _SectionHeader({required this.title, this.action});

  final String title;
  final Widget? action;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Padding(
      padding: const EdgeInsetsDirectional.fromSTEB(4, 8, 0, 6),
      child: Row(
        children: [
          Expanded(
            child: Text(
              title,
              style: theme.textTheme.labelLarge?.copyWith(
                color: theme.colorScheme.primary,
                fontWeight: FontWeight.w600,
              ),
            ),
          ),
          ?action,
        ],
      ),
    );
  }
}

/// Rows of choices in one card, divided by thin lines.
class _ChoiceCard extends StatelessWidget {
  const _ChoiceCard({required this.children});

  final List<Widget> children;

  @override
  Widget build(BuildContext context) => Card(
    margin: EdgeInsets.zero,
    clipBehavior: Clip.antiAlias,
    child: Column(
      children: [
        for (var i = 0; i < children.length; i++) ...[
          if (i > 0) const Divider(height: 1),
          children[i],
        ],
      ],
    ),
  );
}

/// Compact side-by-side automatic choices with the agreed Vista colors.
class _AutoModeCard extends StatelessWidget {
  const _AutoModeCard({
    required this.title,
    required this.subtitle,
    required this.icon,
    required this.tint,
    required this.ink,
    required this.selected,
    required this.busy,
    required this.onTap,
    this.delay,
  });

  final String title;
  final String subtitle;
  final IconData icon;
  final Color tint;
  final Color ink;
  final bool selected;
  final bool busy;
  final VoidCallback onTap;
  final Widget? delay;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return Material(
      color: tint,
      borderRadius: BorderRadius.circular(16),
      child: InkWell(
        borderRadius: BorderRadius.circular(16),
        onTap: onTap,
        child: Container(
          constraints: const BoxConstraints(minHeight: 132),
          padding: const EdgeInsets.all(12),
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(16),
            border: Border.all(
              color: selected ? ink : ink.withValues(alpha: 0.12),
              width: selected ? 2 : 1,
            ),
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Icon(icon, color: ink, size: 20),
                  const Spacer(),
                  if (busy)
                    SizedBox.square(
                      dimension: 16,
                      child: CircularProgressIndicator(
                        strokeWidth: 2,
                        color: ink,
                      ),
                    )
                  else
                    Icon(
                      selected
                          ? Icons.radio_button_checked_rounded
                          : Icons.radio_button_unchecked_rounded,
                      color: ink,
                      size: 19,
                    ),
                ],
              ),
              const SizedBox(height: 9),
              Text(
                title,
                maxLines: 1,
                overflow: TextOverflow.ellipsis,
                style: theme.textTheme.titleSmall?.copyWith(
                  color: ink,
                  fontWeight: FontWeight.w700,
                ),
              ),
              const SizedBox(height: 3),
              Text(
                subtitle,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: theme.textTheme.bodySmall?.copyWith(
                  color: ink.withValues(alpha: 0.82),
                ),
              ),
              if (delay != null) ...[
                const SizedBox(height: 7),
                DefaultTextStyle.merge(
                  style: TextStyle(color: ink),
                  child: delay!,
                ),
              ],
            ],
          ),
        ),
      ),
    );
  }
}


/// One choice: what it is, its delay, and a radio mark; a tap chooses it.
class _ChoiceRow extends StatelessWidget {
  const _ChoiceRow({
    required this.leading,
    required this.title,
    required this.selected,
    required this.busy,
    required this.onTap,
    this.subtitle,
    this.delay,
  });

  final Widget leading;
  final String title;
  final String? subtitle;
  final Widget? delay;
  final bool selected;
  final bool busy;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    final scheme = theme.colorScheme;
    return Material(
      color: selected
          ? scheme.primary.withValues(alpha: 0.08)
          : Colors.transparent,
      child: InkWell(
        onTap: onTap,
        child: Padding(
          padding: const EdgeInsetsDirectional.fromSTEB(14, 12, 12, 12),
          child: Row(
            children: [
              leading,
              const SizedBox(width: 16),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      title,
                      style: theme.textTheme.titleSmall?.copyWith(
                        fontWeight: selected
                            ? FontWeight.w700
                            : FontWeight.w500,
                      ),
                      overflow: TextOverflow.ellipsis,
                    ),
                    if (subtitle != null) ...[
                      const SizedBox(height: 2),
                      Text(
                        subtitle!,
                        style: theme.textTheme.bodySmall?.copyWith(
                          color: scheme.onSurfaceVariant,
                        ),
                        maxLines: 2,
                        overflow: TextOverflow.ellipsis,
                      ),
                    ],
                  ],
                ),
              ),
              if (delay != null) ...[const SizedBox(width: 10), delay!],
              const SizedBox(width: 6),
              SizedBox.square(
                dimension: 24,
                child: busy
                    ? const Padding(
                        padding: EdgeInsets.all(3),
                        child: CircularProgressIndicator(strokeWidth: 2),
                      )
                    : Icon(
                        selected
                            ? Icons.radio_button_checked_rounded
                            : Icons.radio_button_unchecked_rounded,
                        color: selected ? scheme.primary : scheme.outline,
                      ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// A location's real delay as a small badge in its color. While the delays
/// are measured, a small spinner instead of the last results, which may be
/// old (a measurement while offline answers nothing). A location that did
/// not answer is grey, not red: it says nothing is wrong with the app.
class _Delay extends StatelessWidget {
  const _Delay({required this.location, required this.testing});

  final Location location;
  final bool testing;

  @override
  Widget build(BuildContext context) {
    final l = AppLocalizations.of(context);
    final theme = Theme.of(context);
    final muted = theme.colorScheme.onSurfaceVariant;
    final loc = location;
    final (text, color) = testing
        ? ('', muted)
        : loc.answered
        ? (l.milliseconds(loc.pingMs), delayColor(loc.pingMs))
        : loc.pingError.isNotEmpty
        ? (l.noAnswer, muted)
        : ('—', muted);
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
      decoration: BoxDecoration(
        color: color.withValues(alpha: 0.12),
        borderRadius: BorderRadius.circular(999),
      ),
      child: testing
          ? SizedBox.square(
              dimension: 12,
              child: CircularProgressIndicator(strokeWidth: 1.5, color: muted),
            )
          : Text(
              text,
              style: theme.textTheme.labelMedium?.copyWith(
                color: color,
                fontWeight: FontWeight.w700,
              ),
            ),
    );
  }
}
