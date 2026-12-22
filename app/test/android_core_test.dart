import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/core/android_core.dart';
import 'package:vista_vpn/core/core_api.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();

  test('startCore reports startup failures instead of masking them as starting', () async {
    const channel = MethodChannel('app/android');
    final messenger = TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(channel, (call) async {
      switch (call.method) {
        case 'isRunning':
          return false;
        case 'startCore':
          return 'native library could not be loaded';
        default:
          throw MissingPluginException('Unexpected method: ${call.method}');
      }
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));

    await expectLater(
      AndroidCore('/unused').connect(),
      throwsA(
        isA<CoreUnavailable>()
            .having((error) => error.problem, 'problem', CoreProblem.exited)
            .having((error) => error.detail, 'detail', 'native library could not be loaded'),
      ),
    );
  });

  group('AppRouting', () {
    test('All apps mode ignores selections without deleting saved lists', () {
      final routing = AppRouting(
        allApps: true,
        bypass: {'com.example.bypass'},
        only: {'com.example.legacy'},
      );
      expect(routing.checked('com.example.bypass'), isFalse);
      expect(routing.checked('com.example.legacy'), isFalse);
      expect(routing.bypass, contains('com.example.bypass'));
      expect(routing.only, contains('com.example.legacy'));
    });

    test('switching between all and bypass preserves saved lists', () {
      final routing = AppRouting(
        allApps: true,
        bypass: {'com.example.bypass'},
        only: {'com.example.legacy'},
      );
      routing.allApps = false;
      expect(routing.checked('com.example.bypass'), isTrue);
      expect(routing.checked('com.example.legacy'), isFalse);
    });

    test('All apps mode is represented in the routing key', () {
      final routing = AppRouting(
        bypass: {'com.example.bypass'},
        only: {'com.example.legacy'},
      );
      final bypassKey = routing.key;
      routing.allApps = true;
      expect(routing.key, isNot(bypassKey));
    });

    test('import merges packages into the active bypass selection', () {
      final routing = AppRouting(
        bypass: {'com.example.old'},
        only: {'com.example.private'},
      );
      routing.importPackages({'com.example.new'}, merge: true);
      expect(routing.bypass, {'com.example.old', 'com.example.new'});
      expect(routing.only, {'com.example.private'});
    });

    test('import replace changes only the active include selection', () {
      final routing = AppRouting(
        tunnelSelectedApps: true,
        bypass: {'com.example.bypass'},
        only: {'com.example.old'},
      );
      routing.importPackages({'com.example.new'}, merge: false);
      expect(routing.only, {'com.example.new'});
      expect(routing.bypass, {'com.example.bypass'});
    });

    test('import while all-apps mode updates saved bypass list', () {
      final routing = AppRouting(
        allApps: true,
        bypass: {'com.example.old'},
        only: {'com.example.other'},
      );
      routing.importPackages({'com.example.new'}, merge: false);
      expect(routing.bypass, {'com.example.new'});
      expect(routing.only, {'com.example.other'});
    });

    test('toggling an app in bypass mode changes only the bypass list', () {
      final routing = AppRouting(
        bypass: {'com.example.bypass'},
        only: {'com.example.legacy'},
      );
      routing.toggle('com.example.new', true);
      expect(routing.bypass, {'com.example.bypass', 'com.example.new'});
      expect(routing.only, {'com.example.legacy'});
    });

    test('toggling an app while in All apps mode does not change lists', () {
      final routing = AppRouting(
        allApps: true,
        bypass: {'com.example.bypass'},
        only: {'com.example.legacy'},
      );
      routing.toggle('com.example.new', true);
      expect(routing.bypass, {'com.example.bypass'});
      expect(routing.only, {'com.example.legacy'});
    });
  });
}
