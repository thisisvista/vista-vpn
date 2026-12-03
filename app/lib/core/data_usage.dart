import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/foundation.dart';

import 'models.dart';

/// Persistent daily totals from the proxy's routed traffic counters.
/// VPN and Direct are separate routes; no packet contents or destinations
/// are collected.
class DataUsageTracker extends ChangeNotifier {
  DataUsageTracker._(this.file);

  final File file;
  final Map<String, UsageDay> _days = {};
  Future<void> _saveTail = Future.value();
  int? _lastUp, _lastDown, _lastDirectUp, _lastDirectDown;
  DateTime? _lastSavedAt;
  String? _lastDay;

  static Future<DataUsageTracker> load(String path) async {
    final tracker = DataUsageTracker._(File(path));
    try {
      final decoded = jsonDecode(await tracker.file.readAsString());
      if (decoded is Map<String, dynamic>) {
        if (decoded['days'] is Map<String, dynamic>) {
          final days = decoded['days'] as Map<String, dynamic>;
          for (final entry in days.entries) {
            if (entry.value is Map<String, dynamic>) {
              tracker._days[entry.key] =
                  UsageDay.fromJson(entry.key, entry.value as Map<String, dynamic>);
            }
          }
        }
        // Persisting the last sampled counters lets us include traffic that
        // flowed while the Flutter UI was backgrounded or restarted.
        final baseline = decoded['baseline'];
        if (baseline is Map<String, dynamic>) {
          tracker._lastUp = _readInt(baseline['up']);
          tracker._lastDown = _readInt(baseline['down']);
          tracker._lastDirectUp = _readInt(baseline['direct_up']);
          tracker._lastDirectDown = _readInt(baseline['direct_down']);
        }
      }
    } on FileSystemException {
      // First run.
    } on FormatException {
      // A damaged history is ignored; the next sample starts a clean history.
    }
    return tracker;
  }

  UsageTotals totals({int? days, DateTime? now}) {
    final today = _dateKey(now ?? DateTime.now());
    final start = days == null
        ? null
        : DateTime.parse(today).subtract(Duration(days: days - 1));
    var result = const UsageTotals();
    for (final day in _days.values) {
      final date = DateTime.tryParse(day.date);
      if (date == null || (start != null && date.isBefore(start))) continue;
      result = result + day.totals;
    }
    return result;
  }

  List<UsageDay> daysFor({int? days, DateTime? now}) {
    final today = _dateKey(now ?? DateTime.now());
    final start = days == null
        ? null
        : DateTime.parse(today).subtract(Duration(days: days - 1));
    final result = _days.values
        .where((day) {
          final date = DateTime.tryParse(day.date);
          return date != null && (start == null || !date.isBefore(start));
        })
        .toList()
      ..sort((a, b) => b.date.compareTo(a.date));
    return result;
  }

  /// Adds the difference from the previous status sample. A falling counter
  /// means the core restarted, so its current value becomes the new delta.
  void record(Traffic? traffic, {DateTime? now}) {
    if (traffic == null) return;
    final at = now ?? DateTime.now();
    final up = traffic.up < 0 ? 0 : traffic.up;
    final down = traffic.down < 0 ? 0 : traffic.down;
    final directUp = traffic.directUp < 0 ? 0 : traffic.directUp;
    final directDown = traffic.directDown < 0 ? 0 : traffic.directDown;
    final day = _dateKey(at);

    if (_lastUp != null) {
      final vpnUp = _delta(up, _lastUp!);
      final vpnDown = _delta(down, _lastDown!);
      final bypassUp = _delta(directUp, _lastDirectUp!);
      final bypassDown = _delta(directDown, _lastDirectDown!);
      if (vpnUp + vpnDown + bypassUp + bypassDown > 0) {
        final previous = _days[day] ?? UsageDay.empty(day);
        _days[day] = previous.add(
          vpnUp: vpnUp,
          vpnDown: vpnDown,
          directUp: bypassUp,
          directDown: bypassDown,
        );
        notifyListeners();
      }
    }
    _lastUp = up;
    _lastDown = down;
    _lastDirectUp = directUp;
    _lastDirectDown = directDown;

    if (_lastSavedAt == null ||
        at.difference(_lastSavedAt!) >= const Duration(seconds: 10) ||
        day != _lastDay) {
      _lastSavedAt = at;
      _lastDay = day;
      _save();
    }
  }

  static int _delta(int current, int previous) =>
      current >= previous ? current - previous : current;

  static int? _readInt(Object? value) => value is num ? value.toInt() : null;

  /// Writes the latest totals immediately, for orderly app shutdown and tests.
  Future<void> flush() => _save();

  Future<void> clear() async {
    _days.clear();
    notifyListeners();
    await flush();
  }

  Future<void> _save() {
    final snapshot = <String, Object?>{
      'days': {
        for (final entry in _days.entries) entry.key: entry.value.toJson(),
      },
      'baseline': {
        if (_lastUp != null) 'up': _lastUp,
        if (_lastDown != null) 'down': _lastDown,
        if (_lastDirectUp != null) 'direct_up': _lastDirectUp,
        if (_lastDirectDown != null) 'direct_down': _lastDirectDown,
      },
    };
    _saveTail = _saveTail.then((_) async {
      try {
        await file.parent.create(recursive: true);
        await file.writeAsString(
          const JsonEncoder.withIndent('  ').convert(snapshot),
        );
      } on FileSystemException {
        // Keep the in-memory totals for this run.
      }
    });
    return _saveTail;
  }

  static String _dateKey(DateTime date) =>
      '${date.year.toString().padLeft(4, '0')}-'
      '${date.month.toString().padLeft(2, '0')}-'
      '${date.day.toString().padLeft(2, '0')}';
}

class UsageDay {
  const UsageDay({
    required this.date,
    this.vpnUp = 0,
    this.vpnDown = 0,
    this.directUp = 0,
    this.directDown = 0,
  });

  factory UsageDay.empty(String date) => UsageDay(date: date);

  factory UsageDay.fromJson(String date, Map<String, dynamic> json) =>
      UsageDay(
        date: date,
        vpnUp: _number(json['vpn_up']),
        vpnDown: _number(json['vpn_down']),
        directUp: _number(json['direct_up']),
        directDown: _number(json['direct_down']),
      );

  final String date;
  final int vpnUp, vpnDown, directUp, directDown;

  int get vpn => vpnUp + vpnDown;
  int get direct => directUp + directDown;
  int get total => vpn + direct;
  UsageTotals get totals => UsageTotals(
    vpnUp: vpnUp,
    vpnDown: vpnDown,
    directUp: directUp,
    directDown: directDown,
  );

  UsageDay add({
    required int vpnUp,
    required int vpnDown,
    required int directUp,
    required int directDown,
  }) => UsageDay(
    date: date,
    vpnUp: this.vpnUp + vpnUp,
    vpnDown: this.vpnDown + vpnDown,
    directUp: this.directUp + directUp,
    directDown: this.directDown + directDown,
  );

  Map<String, Object?> toJson() => {
    'vpn_up': vpnUp,
    'vpn_down': vpnDown,
    'direct_up': directUp,
    'direct_down': directDown,
  };

  static int _number(Object? value) => value is num ? value.toInt() : 0;
}

class UsageTotals {
  const UsageTotals({
    this.vpnUp = 0,
    this.vpnDown = 0,
    this.directUp = 0,
    this.directDown = 0,
  });

  final int vpnUp, vpnDown, directUp, directDown;
  int get vpn => vpnUp + vpnDown;
  int get direct => directUp + directDown;
  int get total => vpn + direct;

  UsageTotals operator +(UsageTotals other) => UsageTotals(
    vpnUp: vpnUp + other.vpnUp,
    vpnDown: vpnDown + other.vpnDown,
    directUp: directUp + other.directUp,
    directDown: directDown + other.directDown,
  );
}
