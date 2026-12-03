import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/core/data_usage.dart';
import 'package:vista_vpn/core/models.dart';

void main() {
  late Directory dir;
  late DataUsageTracker tracker;

  setUp(() async {
    dir = await Directory.systemTemp.createTemp('vista_usage_');
    tracker = await DataUsageTracker.load('${dir.path}/usage.json');
  });

  tearDown(() async {
    tracker.dispose();
    await dir.delete(recursive: true);
  });

  Traffic traffic(int up, int down, int directUp, int directDown) =>
      Traffic.fromJson({
        'up': up,
        'down': down,
        'direct_up': directUp,
        'direct_down': directDown,
      });

  test('records deltas by route and persists daily totals', () async {
    final now = DateTime(2026, 12, 3, 10);
    tracker.record(traffic(100, 200, 30, 40), now: now);
    tracker.record(traffic(160, 290, 50, 70), now: now.add(const Duration(seconds: 2)));
    await tracker.flush();

    final today = tracker.totals(days: 1, now: now);
    expect(today.vpnUp, 60);
    expect(today.vpnDown, 90);
    expect(today.directUp, 20);
    expect(today.directDown, 30);
    expect(today.total, 200);

    final loaded = await DataUsageTracker.load('${dir.path}/usage.json');
    expect(loaded.totals(days: 1, now: now).total, 200);
    loaded.dispose();
  });

  test('keeps saved totals and seeds fresh counters after app restart', () async {
    final now = DateTime(2026, 12, 3, 10);
    tracker.record(traffic(100, 200, 30, 40), now: now);
    tracker.record(traffic(160, 290, 50, 70), now: now.add(const Duration(seconds: 2)));
    await tracker.flush();

    final restarted = await DataUsageTracker.load('${dir.path}/usage.json');
    restarted.record(
      traffic(20, 30, 5, 10),
      now: now.add(const Duration(seconds: 20)),
    );
    expect(restarted.totals(days: 1, now: now).total, 200);

    restarted.record(
      traffic(50, 80, 15, 20),
      now: now.add(const Duration(seconds: 22)),
    );
    expect(restarted.totals(days: 1, now: now).total, 300);
    await restarted.flush();
    restarted.dispose();
  });

  test('counter reset starts a new core session without negative usage', () {
    final now = DateTime(2026, 12, 3, 10);
    tracker.record(traffic(500, 600, 0, 0), now: now);
    tracker.record(traffic(20, 30, 0, 0), now: now.add(const Duration(seconds: 2)));
    expect(tracker.totals(days: 1, now: now).vpnUp, 20);
    expect(tracker.totals(days: 1, now: now).vpnDown, 30);
  });

  test('clear removes saved history but keeps the live counter baseline', () async {
    final now = DateTime(2026, 12, 3, 10);
    tracker.record(traffic(100, 200, 0, 0), now: now);
    tracker.record(traffic(150, 260, 0, 0), now: now.add(const Duration(seconds: 2)));
    await tracker.clear();
    tracker.record(traffic(170, 300, 0, 0), now: now.add(const Duration(seconds: 4)));
    expect(tracker.totals(days: 1, now: now).total, 60);
  });
}
