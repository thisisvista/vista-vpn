import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/app_settings.dart';
import 'package:vista_vpn/core/core_process.dart';

void main() {
  late Directory dir;

  setUp(() => dir = Directory.systemTemp.createTempSync('app_settings_'));

  test(
    'announcement history and cache survive rapid successive saves',
    () async {
      final settings = AppSettings(file: File('${dir.path}/app-settings.json'));
      settings.update(
        announcementCache: [
          {'id': 'sample', 'enabled': true},
        ],
      );
      settings.update(announcementSeen: {'sample': 1});
      settings.update(announcementAcknowledged: {'sample': 1});
      final deadline = DateTime.now().add(const Duration(seconds: 3));
      AppSettings saved;
      do {
        await Future<void>.delayed(const Duration(milliseconds: 30));
        saved = await AppSettings.load(dir.path);
      } while (saved.announcementAcknowledged.isEmpty &&
          DateTime.now().isBefore(deadline));
      expect(saved.announcementCache.single['id'], 'sample');
      expect(saved.announcementSeen, {'sample': 1});
      expect(saved.announcementAcknowledged, {'sample': 1});
    },
  );
  tearDown(() => dir.deleteSync(recursive: true));

  test('defaults without a file', () async {
    final s = await AppSettings.load(dir.path);
    expect(s.language, '');
    expect(s.locale, isNull);
    expect(s.themeMode, ThemeMode.dark);
    expect(s.closeAction, CloseAction.ask);
    expect(s.signInMethod, SignInMethod.api);
    expect(s.firstRun, isTrue);
    // Starting with Windows is on until the user turns it off.
    expect(s.autostart, isTrue);
    expect(s.autostartShowsWindow, isFalse);
    // Connecting by itself is the user's choice.
    expect(s.autoConnect, isFalse);
  });

  test('saves and loads the choices', () async {
    final s = await AppSettings.load(dir.path);
    s.update(
      language: 'fa',
      themeMode: ThemeMode.dark,
      closeAction: CloseAction.tray,
      signInMethod: SignInMethod.browser,
      firstRun: false,
      autostart: false,
      autostartShowsWindow: true,
      autoConnect: true,
      dismissedUpdate: '1.0.27',
      dismissedUpdateAt: DateTime.utc(2026, 12, 15, 11),
      updateCheckedAt: DateTime.utc(2026, 12, 15, 10),
      updateCheckedBy: '1.0.27',
    );
    // update saves in the background.
    await Future<void>.delayed(const Duration(milliseconds: 200));
    final again = await AppSettings.load(dir.path);
    expect(again.locale, const Locale('fa'));
    expect(again.themeMode, ThemeMode.dark);
    expect(again.closeAction, CloseAction.tray);
    expect(again.signInMethod, SignInMethod.browser);
    expect(again.firstRun, isFalse);
    expect(again.autostart, isFalse);
    expect(again.autostartShowsWindow, isTrue);
    expect(again.autoConnect, isTrue);
    expect(again.dismissedUpdate, '1.0.27');
    expect(again.dismissedUpdateAt, DateTime.utc(2026, 12, 15, 11));
    expect(again.updateCheckedAt, DateTime.utc(2026, 12, 15, 10));
    expect(again.updateCheckedBy, '1.0.27');
  });

  test('optional update notices are snoozed for three days', () {
    final s = AppSettings()
      ..dismissedUpdate = '1.0.27'
      ..dismissedUpdateAt = DateTime.utc(2026, 12, 15, 11);
    expect(
      s.updateNoticeHidden(
        '1.0.27',
        false,
        now: DateTime.utc(2026, 12, 16),
      ),
      isTrue,
    );
    expect(
      s.updateNoticeHidden(
        '1.0.27',
        false,
        now: DateTime.utc(2026, 12, 18, 11, 1),
      ),
      isFalse,
    );
    expect(
      s.updateNoticeHidden(
        '1.0.27',
        true,
        now: DateTime.utc(2026, 12, 16),
      ),
      isFalse,
    );
    expect(
      s.updateNoticeHidden(
        '1.0.28',
        false,
        now: DateTime.utc(2026, 12, 16),
      ),
      isFalse,
    );
  });

  test('maps languages to routing regions', () {
    expect(AppSettings.regionForLanguage('fa'), 'ir');
    expect(AppSettings.regionForLanguage('zh'), 'cn');
    expect(AppSettings.regionForLanguage('ru'), 'ru');
    expect(AppSettings.regionForLanguage('en'), isNull);
    expect(AppSettings.suggestedRegion('en', 'TR'), 'tr');
    expect(AppSettings.suggestedRegion('en', 'US'), '');
    expect(AppSettings.suggestedRegion('fa', 'DE'), 'ir');
  });

  test('country detection covers every supported routing region', () {
    for (final region in AppSettings.regions.where(
      (region) => region.isNotEmpty,
    )) {
      expect(AppSettings.regionForCountries([region.toUpperCase()]), region);
      expect(AppSettings.regionForCountries(['', ' $region ']), region);
    }
    expect(AppSettings.regionForCountries([null, '', 'IR']), 'ir');
    expect(AppSettings.regionForCountries(['invalid', 'TR', 'IR']), 'tr');
    expect(AppSettings.regionForCountries(['US', 'IR', 'IR']), '');
    expect(AppSettings.regionForCountries(['DE', 'CN']), '');
    expect(AppSettings.regionForCountries([null, '', '']), '');
  });

  test('ignores unknown values', () async {
    File('${dir.path}/app-settings.json')
        .writeAsStringSync('{"language": "xx", "theme": "neon", "close": 7}');
    final s = await AppSettings.load(dir.path);
    expect(s.language, '');
    expect(s.themeMode, ThemeMode.dark);
    expect(s.closeAction, CloseAction.ask);
    expect(s.signInMethod, SignInMethod.api);
  });

  test('ignores a malformed update-check preference without losing other settings', () async {
    File('${dir.path}/app-settings.json').writeAsStringSync(
      '{"language":"fa","update_checked_by":7,"auto_connect":true}',
    );
    final s = await AppSettings.load(dir.path);
    expect(s.language, 'fa');
    expect(s.updateCheckedBy, '');
    expect(s.autoConnect, isTrue);
  });

  test('takes the core executable from --core', () {
    expect(
      CoreProcess.executableFrom(['--core=C:/bin/core.exe']),
      'C:/bin/core.exe',
    );
    expect(
      CoreProcess.executableFrom(const []),
      endsWith(
        Platform.isWindows ? r'core\vista-vpn-core.exe' : 'core/vista-vpn-core',
      ),
    );
  });
}
