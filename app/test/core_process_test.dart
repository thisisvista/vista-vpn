import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:vista_vpn/core/core_api.dart';
import 'package:vista_vpn/core/core_process.dart';
import 'package:vista_vpn/core/ports.dart';

/// A core that runs and never answers: it listens nowhere.
class _SilentCore implements Process {
  final _stderr = StreamController<List<int>>();
  final _stdinSink = StreamController<List<int>>();
  late final IOSink _stdin = IOSink(_stdinSink.sink);
  final _exit = Completer<int>();
  bool killed = false;

  @override
  Stream<List<int>> get stdout => const Stream.empty();

  @override
  Stream<List<int>> get stderr => _stderr.stream;

  @override
  IOSink get stdin => _stdin;

  @override
  int get pid => 1;

  @override
  Future<int> get exitCode => _exit.future;

  @override
  bool kill([ProcessSignal signal = ProcessSignal.sigterm]) {
    killed = true;
    _stderr.close();
    if (!_exit.isCompleted) _exit.complete(-1);
    return true;
  }
}

void main() {
  late Directory dir;

  setUp(() => dir = Directory.systemTemp.createTempSync('core_process_'));
  tearDown(() => dir.deleteSync(recursive: true));

  test(
    'a core that runs and does not answer is restarted, then reported',
    () async {
      final port = await findFreePort(20000);
      File('${dir.path}/config.json').writeAsStringSync(
        jsonEncode({
          'dashboard': {'listen': '127.0.0.1:$port'},
        }),
      );
      final exe = File('${dir.path}/core.exe')..writeAsStringSync('');
      final started = <_SilentCore>[];
      final process = CoreProcess(
        executable: exe.path,
        dataDir: dir.path,
        startLimit: const Duration(milliseconds: 50),
        starter: (executable, arguments, {mode = ProcessStartMode.normal}) async {
          final core = _SilentCore();
          started.add(core);
          return core;
        },
      );
      Future<CoreProblem> problem() async {
        try {
          await process.connect();
        } on CoreUnavailable catch (e) {
          return e.problem;
        }
        fail('connected');
      }

      Future<void> wait() =>
          Future<void>.delayed(const Duration(milliseconds: 80));

      expect(await problem(), CoreProblem.starting);
      expect(started, hasLength(1));
      expect(await problem(), CoreProblem.starting);
      expect(started, hasLength(1));

      for (var i = 1; i <= CoreProcess.maxRestarts; i++) {
        await wait();
        expect(await problem(), CoreProblem.starting);
        expect(started, hasLength(i + 1));
        expect(started[i - 1].killed, isTrue);
      }
      await wait();
      expect(await problem(), CoreProblem.notAnswering);
      expect(started, hasLength(CoreProcess.maxRestarts + 1));

      process.retryNow();
      expect(await problem(), CoreProblem.starting);
      expect(started, hasLength(CoreProcess.maxRestarts + 2));
      expect(started[CoreProcess.maxRestarts].killed, isTrue);
    },
  );
}
