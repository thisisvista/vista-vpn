import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/core/android_core.dart';

AppRouting routing() => AppRouting(
  allApps: false,
  bypass: {'my.bank'},
  only: {},
  suggested: {'ir.bale', 'cab.snapp.passenger'},
);

void main() {
  test('only manually selected apps are bypassed until suggestions are applied', () {
    final r = routing();
    expect(r.checked('ir.bale'), isFalse);
    expect(r.checked('my.bank'), isTrue);
    r.toggle('ir.bale', true);
    expect(r.checked('ir.bale'), isTrue);
    r.toggle('ir.bale', false);
    expect(r.checked('ir.bale'), isFalse);
    expect(r.declined, {'ir.bale'});
  });

  test('suggested apps can be selected in one action and declined ones stay off', () {
    final r = routing();
    expect(r.checkSuggested(['ir.bale', 'org.telegram']), 1);
    expect(r.checked('ir.bale'), isTrue);
    expect(r.checked('cab.snapp.passenger'), isFalse);
    expect(r.checkSuggested(['ir.bale']), 0);

    r.toggle('ir.bale', false);
    expect(r.declined, {'ir.bale'});
    expect(r.checkSuggested(['ir.bale']), 1);
    expect(r.declined, isEmpty);
    expect(r.checked('ir.bale'), isTrue);
  });

  test('user selections outside the regional list are not marked declined', () {
    final r = routing();
    r.toggle('my.bank', false);
    expect(r.declined, isEmpty);
  });

  test('Tunnel Selected Apps edits only the VPN allow-list', () {
    final r = AppRouting(
      tunnelSelectedApps: true,
      bypass: {'com.example.direct'},
      only: {'com.example.vpn'},
      suggested: {'com.example.direct'},
    );
    expect(r.mode, 'include');
    expect(r.checked('com.example.vpn'), isTrue);
    expect(r.checked('com.example.direct'), isFalse);
    r.toggle('com.example.new-vpn', true);
    expect(r.only, {'com.example.vpn', 'com.example.new-vpn'});
    expect(r.bypass, {'com.example.direct'});
    expect(r.declined, isEmpty);
    r.toggle('com.example.vpn', false);
    expect(r.only, {'com.example.new-vpn'});
  });

  test('All apps mode ignores selections without deleting saved lists', () {
    final r = AppRouting(
      allApps: true,
      bypass: {'com.example.bypass'},
      only: {'com.example.legacy'},
      suggested: {'com.example.bypass'},
    );
    expect(r.checked('com.example.bypass'), isFalse);
    expect(r.checkSuggested(['com.example.bypass']), 0);
    r.toggle('com.example.new', true);
    expect(r.bypass, {'com.example.bypass'});
    expect(r.only, {'com.example.legacy'});
  });

  test('the count excludes selected apps no longer installed', () {
    final r = AppRouting(
      bypass: {'com.example.present', 'com.example.missing'},
      only: {},
      missing: {'com.example.missing'},
    );
    expect(r.chosenCount, 1);
    expect(r.checked('com.example.missing'), isTrue);
  });

  test('the key changes with bypass selections and all-app mode', () {
    final r = routing();
    final before = r.key;
    r.toggle('org.telegram', true);
    expect(r.key, isNot(before));
    final selectedKey = r.key;
    r.allApps = true;
    expect(r.key, isNot(selectedKey));
  });
}
