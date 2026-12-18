import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';

/// Stops animations below this widget while the app cannot be seen. The VPN
/// service continues running; only invisible Flutter tickers are suspended.
class StillWhenHidden extends StatefulWidget {
  const StillWhenHidden({super.key, required this.child});

  final Widget child;

  @override
  State<StillWhenHidden> createState() => _StillWhenHiddenState();
}

class _StillWhenHiddenState extends State<StillWhenHidden> {
  late final AppLifecycleListener _lifecycle;

  @override
  void initState() {
    super.initState();
    _lifecycle = AppLifecycleListener(
      onStateChange: (_) {
        if (mounted) setState(() {});
      },
    );
  }

  @override
  void dispose() {
    _lifecycle.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    // Inactive is still visible: a window that simply has no focus.
    final visible = switch (SchedulerBinding.instance.lifecycleState) {
      AppLifecycleState.hidden ||
      AppLifecycleState.paused ||
      AppLifecycleState.detached => false,
      _ => true,
    };
    return TickerMode(enabled: visible, child: widget.child);
  }
}
