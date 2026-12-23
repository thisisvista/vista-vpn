import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/l10n/app_localizations.dart';
import 'package:vista_vpn/ui/format.dart';
import 'package:vista_vpn/ui/settings_page.dart';

void main() {
  test('search normalization handles Persian and Arabic keyboard variants', () {
    expect(foldForSearch('كتاب'), 'کتاب');
    expect(foldForSearch('اتصال‌خودکار'), 'اتصال خودکار');
    expect(foldForSearch('  WARP  '), 'warp');
  });

  test('settings index points to the sections containing its settings', () {
    final l = lookupAppLocalizations(const Locale('en'));
    final index = settingsIndex(l);
    expect(index.toSet().length, index.length);
    expect(index, contains((SettingsSection.general, l.language)));
    expect(index, contains((SettingsSection.connection, l.transport)));
    expect(index, contains((SettingsSection.upstreamProxy, l.upstreamProxy)));
    expect(index, contains((SettingsSection.dns, l.dnsCustom)));
    expect(index, contains((SettingsSection.advanced, l.webDashboard)));
  });
}
