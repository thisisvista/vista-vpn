import 'package:flutter/foundation.dart';
import 'package:flutter/services.dart';

import '../app_settings.dart';
import 'core_api.dart';

/// An app installed on the phone.
@immutable
class InstalledApp {
  const InstalledApp(this.package, this.label, {this.launcher = true});

  final String package;
  final String label;

  /// It has a launcher icon; the others are mostly the system's.
  final bool launcher;
}

/// Per-app routing: the selected apps are bypassed; all other apps use the VPN.
class AppRouting {
  AppRouting({
    this.allApps = false,
    this.tunnelSelectedApps = false,
    required this.bypass,
    required this.only,
    Set<String>? suggested,
    Set<String>? declined,
    Set<String>? missing,
  }) : suggested = suggested ?? <String>{},
       declined = declined ?? <String>{},
       missing = missing ?? <String>{};

  /// Route every app through the VPN, without changing either saved list.
  bool allApps;

  /// Route only explicitly selected apps through the VPN.
  bool tunnelSelectedApps;

  /// Apps that connect directly when Bypass Selected Apps is active.
  final Set<String> bypass;

  /// Apps that use the VPN when Tunnel Selected Apps is active.
  final Set<String> only;

  /// Apps in the current routing region's direct-connect suggestion list.
  final Set<String> suggested;

  /// Suggested apps the user explicitly unchecked; never re-added automatically.
  final Set<String> declined;

  /// Chosen packages that are not currently installed; kept for reinstall.
  final Set<String> missing;

  /// The active routing mode understood by Android.
  String get mode => allApps
      ? 'all'
      : tunnelSelectedApps
          ? 'include'
          : 'exclude';

  Set<String> get _chosen => tunnelSelectedApps ? only : bypass;

  /// Number of selected apps that are still installed.
  int get chosenCount => _chosen.where((p) => !missing.contains(p)).length;

  /// Packages selected in the active mode, in stable order.
  List<String> get chosenPackages => _chosen.toList()..sort();

  /// Imports installed packages into the active selection list.
  void importPackages(Set<String> packages, {required bool merge}) {
    // All-apps mode preserves both saved lists. Import into the bypass list,
    // which is the default per-app selection when the user leaves this mode.
    if (allApps) {
      if (!merge) {
        bypass.retainAll(packages);
      }
      bypass.addAll(packages);
      return;
    }
    final selected = _chosen;
    if (!merge) {
      for (final package in selected.difference(packages).toList()) {
        toggle(package, false);
      }
    }
    for (final package in packages) {
      toggle(package, true);
    }
  }

  /// Whether [package] is selected in the active per-app mode.
  bool checked(String package) => allApps
      ? false
      : tunnelSelectedApps
          ? only.contains(package)
          : bypass.contains(package);

  /// Changes the active list and remembers a declined regional suggestion.
  void toggle(String package, bool value) {
    if (allApps) return;
    final selected = tunnelSelectedApps ? only : bypass;
    if (value) {
      selected.add(package);
    } else {
      selected.remove(package);
    }
    if (!allApps && !tunnelSelectedApps && suggested.contains(package)) {
      value ? declined.remove(package) : declined.add(package);
    }
  }

  /// Checks the installed regional suggestions, including those declined
  /// earlier. Returns the number that were not already selected.
  int checkSuggested(Iterable<String> installed) {
    if (allApps || tunnelSelectedApps) return 0;
    final mine = installed.where(suggested.contains).toSet();
    declined.removeAll(mine);
    final add = mine..removeAll(bypass);
    bypass.addAll(add);
    return add.length;
  }

  /// A key that changes with the mode and either saved selection list.
  String get key => [
    mode,
    ...[bypass, only].map((s) => (s.toList()..sort()).join(',')),
  ].join('|');
}

/// The user did not allow the app to set up a VPN.
class VpnNotAllowed implements Exception {
  const VpnNotAllowed();
}

/// The core on Android: it runs in this app's process. It starts with the
/// proxy off while the UI is open, so settings and accounts work; turned
/// on, a foreground service (android/.../CoreService.kt) keeps it running
/// for other apps while the UI is closed. The UI talks to it through the
/// same HTTP API.
class AndroidCore {
  static const _channel = MethodChannel('app/android');

  /// A Quick Settings long-press returns the existing UI to Home.
  static final homeRequests = ValueNotifier<int>(0);

  /// Active per-app routing mode, shared by Settings and the home quick switch.
  static final appRoutingMode = ValueNotifier<String>('exclude');

  static void listenForHomeRequests() {
    _channel.setMethodCallHandler((call) async {
      if (call.method == 'openHome') homeRequests.value++;
    });
  }

  /// The core's data folder inside the app's private storage.
  static Future<String> dataDir() async =>
      await _channel.invokeMethod<String>('dataDir') ?? '';

  /// Only a new installation asks Android for country codes. It does not
  /// read persistent identifiers, change the language, or modify saved routing.
  static Future<void> prepareFirstRunRouting(
    AppSettings settings, {
    String? systemCountry,
  }) async {
    if (!settings.firstRun) return;
    Map<String, String>? countries;
    try {
      countries = await _channel
          .invokeMapMethod<String, String>('routingCountries')
          .timeout(const Duration(seconds: 2));
    } on Exception {
      // No telephony, an unavailable platform service, or a failed call:
      // the system country still supplies a language-independent fallback.
    }
    settings.firstRunRegion = AppSettings.regionForCountries([
      countries?['network_country'],
      countries?['sim_country'],
      systemCountry,
    ]);
  }

  AndroidCore(this._dataDir);

  final String _dataDir;

  /// Opens a client of the core, starting the core (off) when it does not
  /// run; it throws [CoreUnavailable] until the core answers.
  Future<CoreApi> connect() async {
    if (await _channel.invokeMethod<bool>('isRunning') != true) {
      final error = await _channel.invokeMethod<String>('startCore');
      if (error != null) throw CoreUnavailable(CoreProblem.exited, error);
      throw const CoreUnavailable(CoreProblem.starting);
    }
    try {
      final api = CoreApi(await CoreLocator.locate(_dataDir));
      try {
        await api.status();
        return api;
      } on Exception {
        api.close();
        rethrow;
      }
    } on CoreUnavailable {
      // Started, and its API is still coming up.
      throw const CoreUnavailable(CoreProblem.starting);
    }
  }

  /// Turns the VPN on (asking the user for the VPN permission the first
  /// time) or off. It throws [VpnNotAllowed] when the user refuses.
  static Future<void> setOn(bool on) async {
    try {
      await _channel.invokeMethod<void>('setOn', {'on': on});
    } on PlatformException catch (e) {
      if (e.code == 'vpn_denied') throw const VpnNotAllowed();
      throw CoreApiException(0, e.message ?? e.code);
    }
  }

  /// The connection mode: 'vpn' (every app on the phone) or 'proxy' (only
  /// apps set up to use the local proxy). Read at start ([loadMode]).
  static final mode = ValueNotifier<String>('vpn');

  static Future<void> loadMode() async {
    mode.value = await _channel.invokeMethod<String>('connectionMode') ?? 'vpn';
    showSpeed.value = await _channel.invokeMethod<bool>('showSpeed') ?? false;
    killSwitch.value = await _channel.invokeMethod<bool>('killSwitchEnabled') ?? true;
    isTv = await _channel.invokeMethod<bool>('isTv') ?? false;
  }

  /// Whether this is a TV, worked with a remote: the home page then says
  /// "press" rather than "tap". Read at start ([loadMode]).
  static bool isTv = false;

  /// Whether the notification shows the speed (CoreService.kt reads it).
  static final showSpeed = ValueNotifier<bool>(false);

  /// Kill Switch defaults to on for new installs; the user's choice persists.
  static final killSwitch = ValueNotifier<bool>(true);

  static Future<void> setKillSwitch(bool on) async {
    await _channel.invokeMethod<void>('setKillSwitchEnabled', {'on': on});
    killSwitch.value = on;
  }

  static Future<void> setShowSpeed(bool on) async {
    await _channel.invokeMethod<void>('setShowSpeed', {'on': on});
    showSpeed.value = on;
  }

  /// Keeps the mode; a running proxy switches at once. Switching to the
  /// VPN the first time turns it off and on again, so Android asks for the
  /// VPN permission; it throws [VpnNotAllowed] when the user refuses.
  static Future<void> setMode(String value) async {
    try {
      await _channel.invokeMethod<void>('setConnectionMode', {'mode': value});
      mode.value = value;
    } on PlatformException catch (e) {
      if (e.code != 'vpn_denied') rethrow;
      await setOn(false);
      await _channel.invokeMethod<void>('setConnectionMode', {'mode': value});
      mode.value = value;
      await setOn(true);
    }
  }

  /// Sends this app's WebViews through the proxy at [address]
  /// ("127.0.0.1:port"), or straight out again when it is null. Reports
  /// false when this phone's WebView cannot take a proxy; the views then
  /// connect by themselves.
  static Future<bool> setWebViewProxy(String? address) async =>
      await _channel.invokeMethod<bool>('setWebViewProxy', {
        'address': address,
      }) ??
      false;

  /// Saves [bytes] as a file where the user picks, with the system's
  /// dialog; the file's name, or null when the user backed out.
  static Future<String?> saveFile(
    String name,
    Uint8List bytes, {
    String mime = 'application/zip',
  }) => _channel.invokeMethod<String>('saveFile', {
    'name': name,
    'bytes': bytes,
    'mime': mime,
  });

  /// The bytes of a file the user picks with the system's dialog, or null
  /// when the user backed out. Read to the end: a provider's reported size
  /// can be wrong.
  static Future<Uint8List?> openFile({
    List<String> mimes = const ['application/zip', 'application/octet-stream'],
  }) => _channel.invokeMethod<Uint8List>('openFile', {'mimes': mimes});

  /// The installed apps but this one, the system's too.
  static Future<List<InstalledApp>> installedApps() async {
    final list = await _channel.invokeListMethod<Map<Object?, Object?>>(
      'installedApps',
    );
    return [
      for (final m in list ?? const <Map<Object?, Object?>>[])
        InstalledApp(
          '${m['package']}',
          '${m['label']}',
          launcher: m['launcher'] != false,
        ),
    ];
  }

  /// An app's icon as PNG.
  static Future<Uint8List?> appIcon(String package) =>
      _channel.invokeMethod<Uint8List>('appIcon', {'package': package});

  /// Which apps use the VPN.
  static Future<AppRouting> appRouting() async {
    final m =
        await _channel.invokeMapMethod<String, Object?>('appRouting') ??
        const {};
    Set<String> set(String key) => {
      for (final p in (m[key] as List<Object?>? ?? const [])) '$p',
    };
    final storedMode = switch (m['mode']) {
      'all' => 'all',
      'include' => 'include',
      _ => 'exclude',
    };
    appRoutingMode.value = storedMode;
    return AppRouting(
      allApps: storedMode == 'all',
      tunnelSelectedApps: storedMode == 'include',
      bypass: set('bypass'),
      only: set('only'),
      suggested: set('region'),
      declined: set('declined'),
      missing: set('missing'),
    );
  }

  /// Keeps which apps use the VPN; [apply] sets a running VPN up again.
  static Future<void> setAppRouting(AppRouting r, {required bool apply}) async {
    final mode = r.mode;
    await _channel.invokeMethod<void>('setAppRouting', {
      'mode': mode,
      'bypass': r.bypass.toList(),
      'only': r.only.toList(),
      'declined': r.declined.toList(),
      'apply': apply,
    });
    appRoutingMode.value = mode;
  }

  /// Changes between all-app VPN and bypass-selected-apps, preserving saved lists.
  static Future<void> setAppRoutingMode(String value) async {
    await _channel.invokeMethod<void>('setAppRoutingMode', {'mode': value});
    appRoutingMode.value = value;
  }

  /// The phone's main processor type, such as arm64-v8a.
  static Future<String> abi() async =>
      await _channel.invokeMethod<String>('abi') ?? '';

  /// Opens [url] in the app that handles it (such as a tg:// link).
  /// Downloads, verifies and hands a Vista APK to Android's package installer.
  static Future<bool> installApk(String url) async =>
      await _channel.invokeMethod<bool>('installApk', {'url': url}) ?? false;

  static Future<bool> openUrl(String url) async =>
      await _channel.invokeMethod<bool>('openUrl', {'url': url}) ?? false;
}
