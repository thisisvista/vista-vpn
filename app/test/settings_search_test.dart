import 'dart:convert';
import 'dart:io';

import 'package:flutter/widgets.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/l10n/app_localizations.dart';
import 'package:vista_vpn/ui/format.dart';
import 'package:vista_vpn/ui/settings_page.dart';

/// The settings-section builders in settings_page.dart. This lets the test
/// verify that every visible setting is searchable in its actual section.
const _builders = {
  'network': SettingsSection.network,
  'warp': SettingsSection.warp,
  'general': SettingsSection.general,
  'connection': SettingsSection.connection,
  'bypass': SettingsSection.relay,
  'upstreamProxy': SettingsSection.upstreamProxy,
  'edge': SettingsSection.edge,
  'fragment': SettingsSection.fragment,
  'routing': SettingsSection.routing,
  'routingWarp': SettingsSection.routing,
  'tun': SettingsSection.tun,
  'dns': SettingsSection.dns,
  'advanced': SettingsSection.advanced,
};

/// Localization keys used as setting labels or titles, assigned to the
/// section whose builder contains them.
Set<(SettingsSection, String)> _titlesInSource(String source) {
  final starts = <(int, String)>[
    for (final m in RegExp(
      r'\n  Widget _(\w+)\(AppLocalizations l',
    ).allMatches(source))
      (m.start, m.group(1)!),
  ];

  SettingsSection? sectionAt(int position) {
    SettingsSection? found;
    for (final (at, name) in starts) {
      if (at <= position) {
        found = _builders[name];
      } else {
        break;
      }
    }
    return found;
  }

  final titles = <(SettingsSection, String)>{};
  for (final pattern in [
    r'\blabel: l\.(\w+)',
    r'\btitle: l\.(\w+)',
    r'\btitle: Text\(l\.(\w+)\)',
  ]) {
    for (final m in RegExp(pattern).allMatches(source)) {
      final section = sectionAt(m.start);
      if (section != null) titles.add((section, m.group(1)!));
    }
  }
  return titles;
}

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

  test('the search index holds every setting the sections show', () {
    final source = File('lib/ui/settings_page.dart').readAsStringSync();
    final english = jsonDecode(
      File('lib/l10n/app_en.arb').readAsStringSync(),
    ) as Map<String, Object?>;
    final l = lookupAppLocalizations(const Locale('en'));
    final index = settingsIndex(l).toSet();

    final missing = <String>[];
    for (final (section, key) in _titlesInSource(source)) {
      final text = english[key];
      // localeName is platform metadata, not a searchable setting label.
      if (text is! String) continue;
      if (!index.contains((section, text))) {
        missing.add('$key (${section.name})');
      }
    }
    expect(
      missing,
      isEmpty,
      reason:
          'These settings cannot be found by searching. Add them to '
          'settingsIndex in lib/ui/settings_page.dart: ${missing.join(', ')}',
    );
  });

  test('the search index has no entry the sections no longer show', () {
    final source = File('lib/ui/settings_page.dart').readAsStringSync();
    final english = jsonDecode(
      File('lib/l10n/app_en.arb').readAsStringSync(),
    ) as Map<String, Object?>;
    final shown = {
      for (final (section, key) in _titlesInSource(source))
        if (english[key] is String) (section, english[key] as String),
    };
    final stale = [
      for (final entry in settingsIndex(lookupAppLocalizations(const Locale('en'))))
        if (!shown.contains(entry)) '${entry.$2} (${entry.$1.name})',
    ];
    expect(
      stale,
      isEmpty,
      reason:
          'These are in settingsIndex but no section shows them any more: '
          '${stale.join(', ')}',
    );
  });
}
