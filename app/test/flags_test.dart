import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:flutter_svg/flutter_svg.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/core/core_api.dart';
import 'package:vista_vpn/core/remote_flags.dart';
import 'package:vista_vpn/ui/widgets.dart';

/// A core that has one flag the app does not bundle.
class _FlagCore implements CoreApi {
  final asked = <String>[];

  @override
  Future<Uint8List?> flag(String code) async {
    asked.add(code);
    return code == 'xy'
        ? Uint8List.fromList(
            utf8.encode(
              '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 4 3">'
              '<rect width="4" height="3" fill="#239f40"/></svg>',
            ),
          )
        : null;
  }

  @override
  dynamic noSuchMethod(Invocation invocation) => super.noSuchMethod(invocation);
}

void main() {
  test('the app carries exactly the flags it lists', () {
    final files = {
      for (final f in Directory('assets/flags').listSync())
        if (f.path.endsWith('.svg'))
          f.uri.pathSegments.last.replaceAll('.svg', ''),
    };
    expect(files, bundledFlags);
  });

  testWidgets('a flag the app lacks comes from the core, once', (tester) async {
    final core = _FlagCore();
    RemoteFlags.use(core);
    Widget flags() => const MaterialApp(
      home: Row(
        children: [
          CountryFlag(code: 'NL'),
          CountryFlag(code: 'XY'),
          CountryFlag(code: 'ZZ'),
        ],
      ),
    );
    await tester.pumpWidget(flags());
    await tester.pumpAndSettle();

    // NL is bundled; XY comes from the core; ZZ has no flag.
    expect(core.asked, ['xy', 'zz']);
    expect(find.byType(SvgPicture), findsNWidgets(2));
    expect(find.text('ZZ'), findsOneWidget);

    await tester.pumpWidget(flags());
    await tester.pumpAndSettle();
    expect(core.asked, ['xy', 'zz'], reason: 'asked once per run');
  });
}
