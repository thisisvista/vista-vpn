package com.vista.vpn

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ApplicationInfo
import android.content.pm.PackageManager
import android.content.pm.ServiceInfo
import android.net.ConnectivityManager
import android.net.Network
import android.net.LinkProperties
import android.net.NetworkCapabilities
import android.net.NetworkRequest
import android.net.VpnService
import android.os.Build
import android.os.PowerManager
import android.os.Handler
import android.os.Looper
import android.util.Log
import android.widget.Toast
import java.io.File
import java.security.MessageDigest
import java.util.Locale
import java.util.concurrent.Executors

/**
 * The Go core (core/mobile, built into libs/core.aar by gomobile) runs in
 * this process. While the UI is open it runs with the proxy off, so the
 * settings and the accounts work. Turned on (the app's button, the Quick
 * Settings tile), this service keeps the core running in the foreground.
 * In VPN mode it is also the phone's VPN: it runs hev-socks5-tunnel on the
 * VPN's TUN device (Tun2Socks), which sends every app's traffic to the core; the
 * app itself is left out of the VPN, so the core's own connections go straight
 * out. In proxy mode there is no VPN: only apps set up to use the local
 * proxy (127.0.0.1 and the proxy port) go through it. The notification's
 * Stop action turns it off.
 */
class CoreService : VpnService() {
    private val main = Handler(Looper.getMainLooper())

    /** The country the notification shows; "" for "Connecting…", NO_NETWORK for none. */
    private var shownCountry: String? = null

    /** The local proxy the notification names (proxy mode); "" for none. */
    private var shownProxy = ""

    /** The speed the notification shows (the user's choice); "" for none. */
    private var shownSpeed = ""


    /** Android reported that no network is connected (no Wi-Fi, no mobile data). */
    @Volatile
    private var offline = false

    /** onDestroy ran: a network callback still in flight must not post again. */
    @Volatile
    private var destroyed = false

    /**
     * Keeps the notification on the country the traffic leaves from, and
     * app selections are only those explicitly chosen by the user.
     */
    private val watchCountry = object : Runnable {
        override fun run() {
            if (destroyed) return
            // Turned off: the notification goes with the service. Posting it
            // now, between Android removing it and onDestroy, would leave it
            // behind with no service.
            if (!on) return
            if (!mobile.Mobile.running()) {
                Log.e(TAG, "the core stopped; turning the VPN off")
                turnOff(this@CoreService)
                return
            }
            // The core finished its attempts: the VPN and its notification go too.
            if (!mobile.Mobile.isOn()) {
                Log.w(TAG, "the connect was given up; turning the VPN off")
                turnOff(this@CoreService)
                return
            }
            // If the packet processor exits unexpectedly, JNI keeps the
            // VPN device open and drains/discards its packets. Retry the
            // processor on that same device when a physical network is back;
            // never tear down the VPN route just because the tunnel engine
            // needs to restart.
            if (Tun2Socks.ended() && !offline) {
                if (!killSwitchEnabled(this@CoreService)) {
                    Log.e(TAG, "the VPN packet processor ended and Kill Switch is off; turning the VPN off")
                    turnOff(this@CoreService)
                    return
                }
                val mtu = mobile.Mobile.tunMTU().takeIf { it > 0 } ?: MTU
                val config = mobile.Mobile.tunConfig(mtu)
                if (Tun2Socks.restart(config)) {
                    Log.w(TAG, "Kill Switch is holding the VPN route while the packet processor restarts")
                } else {
                    Log.e(TAG, "the packet processor restart could not be requested; Kill Switch continues dropping packets")
                }
            }
            val code = when {
                mobile.Mobile.connectPending() -> ""
                offline -> NO_NETWORK
                mobile.Mobile.running() -> mobile.Mobile.exitCountry()
                else -> ""
            }
            connected = on && code.length == 2
            ConnectWidget.updateAll(this@CoreService)
            // Proxy mode names the address apps connect to; the VPN needs none.
            val proxy = if (usesVpn(this@CoreService) || !mobile.Mobile.running()) "" else mobile.Mobile.proxyAddress()
            val speed = if (showSpeed(this@CoreService) && !offline && mobile.Mobile.running()) speedText(mobile.Mobile.speed()) else ""
            if (code != shownCountry || proxy != shownProxy || speed != shownSpeed) {
                shownCountry = code
                shownProxy = proxy
                shownSpeed = speed
                getSystemService(NotificationManager::class.java).notify(NOTIFICATION_ID, notification(code))
            }
            // The speed changes all the time: shown, it is read more often.
            main.postDelayed(this, if (showSpeed(this@CoreService)) SPEED_POLL_MS else COUNTRY_POLL_MS)
        }
    }

    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    /**
     * Tells the core about the phone's network (apps may not read the route
     * table): lost, and back or another one, so the core reconnects to
     * Mozilla at once, and the app and the notification say at once when
     * there is none. The VPN follows it as its underlying network.
     *
     * The network watched is the best one that is not a VPN. This app's own
     * default network is no good for that on Android 12 and later: it can be
     * this VPN, whatever the app list says, and then a switch from Wi-Fi to
     * mobile data reached no one, the VPN stayed on the Wi-Fi that was gone,
     * and apps said "Waiting for network".
     */
    /**
     * Makes a local, one-way fingerprint of the active physical network.
     * Only transport, interface, default gateway and DNS are hashed; raw
     * values are never passed to Go or persisted. An unavailable/unknown
     * network returns an empty identity and is never remembered.
     */
    private fun networkIdentity(network: Network): String {
        val connectivity = getSystemService(ConnectivityManager::class.java)
        val caps = connectivity.getNetworkCapabilities(network) ?: return ""
        val link = connectivity.getLinkProperties(network) ?: return ""
        val transport = when {
            caps.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "wifi"
            caps.hasTransport(NetworkCapabilities.TRANSPORT_CELLULAR) -> "cellular"
            caps.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "ethernet"
            else -> return ""
        }
        val gateway = link.routes.firstOrNull { it.isDefaultRoute }?.gateway?.hostAddress.orEmpty()
        val dns = link.dnsServers.mapNotNull { it.hostAddress }.sorted().joinToString(",")
        if (gateway.isBlank() && dns.isBlank()) return ""
        val material = listOf("vista-network-v1", transport, link.interfaceName.orEmpty(), gateway, dns)
            .joinToString("|")
        val digest = MessageDigest.getInstance("SHA-256").digest(material.toByteArray(Charsets.UTF_8))
        return digest.joinToString("") { (it.toInt() and 0xff).toString(16).padStart(2, '0') }
    }

    private fun watchNetwork() {
        if (networkCallback != null) return
        val callback = object : ConnectivityManager.NetworkCallback() {
            private var current: Network? = null
            private var currentIdentity = ""
            private var lost = false

            private fun refreshIdentity(network: Network) {
                if (network != current) return
                val identity = networkIdentity(network)
                if (identity.isBlank() || identity == currentIdentity) return
                currentIdentity = identity
                // A route, gateway, DNS or transport change can happen while
                // Android keeps the same Network handle. Treat its new
                // fingerprint as a network change so scoped DNS/WARP routes
                // are rebuilt instead of waiting for onAvailable/onLost.
                mobile.Mobile.networkChangedWithIdentity(true, identity)
            }

            override fun onAvailable(network: Network) {
                // This VPN's own network is no underlying one.
                val caps = getSystemService(ConnectivityManager::class.java).getNetworkCapabilities(network)
                if (caps?.hasTransport(NetworkCapabilities.TRANSPORT_VPN) == true) return
                // A "no network" report from an earlier run of the VPN is
                // taken back too, or the core would wait for a network.
                val changed = (current != null && current != network) || (current == null && lost) || reportedDown
                current = network
                currentIdentity = networkIdentity(network)
                lost = false
                setUnderlyingNetworks(arrayOf(network))
                if (changed) reportedDown = false
                // A new Android Network handle can have the same fingerprint.
                // Force the reconnect on handle transitions, just as Arman does.
                mobile.Mobile.networkChangedWithIdentityAndForce(true, networkIdentity(network), changed)
                if (offline) {
                    offline = false
                    refreshNotification()
                }
            }

            override fun onLost(network: Network) {
                if (network != current) return // another one took over already
                current = null
                currentIdentity = ""
                lost = true
                setUnderlyingNetworks(null)
                mobile.Mobile.networkChangedWithIdentity(false, "")
                reportedDown = true
                offline = true
                refreshNotification()
            }

            override fun onLinkPropertiesChanged(network: Network, linkProperties: LinkProperties) {
                refreshIdentity(network)
            }

            override fun onCapabilitiesChanged(network: Network, networkCapabilities: NetworkCapabilities) {
                refreshIdentity(network)
            }
        }
        try {
            val connectivity = getSystemService(ConnectivityManager::class.java)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S) {
                val request = NetworkRequest.Builder()
                    .addCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET)
                    .addCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN)
                    .build()
                connectivity.registerBestMatchingNetworkCallback(request, callback, main)
            } else {
                connectivity.registerDefaultNetworkCallback(callback)
            }
            networkCallback = callback
            // With no network at all the callback reports nothing: say so now.
            if (!hasNetwork(connectivity)) {
                mobile.Mobile.networkChanged(false)
                reportedDown = true
                offline = true
                refreshNotification()
            }
        } catch (e: Exception) {
            Log.w(TAG, "watching the network failed", e)
        }
    }

    /** Whether a network other than a VPN can reach the internet. */
    @Suppress("DEPRECATION") // allNetworks: the one way to list them all
    private fun hasNetwork(connectivity: ConnectivityManager): Boolean =
        connectivity.allNetworks.any { network ->
            val caps = connectivity.getNetworkCapabilities(network)
            caps != null &&
                caps.hasCapability(NetworkCapabilities.NET_CAPABILITY_INTERNET) &&
                !caps.hasTransport(NetworkCapabilities.TRANSPORT_VPN)
        }

    /** Shows the network state in the notification now, not at the next poll. */
    private fun refreshNotification() {
        if (destroyed) return
        main.removeCallbacks(watchCountry)
        main.post(watchCountry)
    }

    private fun stopWatchingNetwork() {
        val callback = networkCallback ?: return
        networkCallback = null
        try {
            getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(callback)
        } catch (e: Exception) {
            // Not registered.
        }
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        if (intent?.action == ACTION_STOP) {
            turnOff(this)
            return START_NOT_STICKY
        }
        if (intent?.action == ACTION_RESTART) {
            // Match Arman's notification action: rebuild the core engine from
            // scratch off the main thread, then recreate Android's TUN bridge.
            if (on && !disconnecting) {
                // Restart and disconnect share one lifecycle queue. A restart
                // already in flight must finish before disconnect turns the
                // core off; a queued restart must re-check the off state.
                disconnectExecutor.execute {
                    if (!on || disconnecting) return@execute
                    try {
                        mobile.Mobile.restart()
                    } catch (e: Throwable) {
                        Log.e(TAG, "restarting the VPN core failed", e)
                    }
                    // Tun2Socks.stop() joins its native worker. Do it here,
                    // not in startTunnel() on Android's main thread: startTunnel
                    // calls Tun2Socks.start(), which first stops any old worker.
                    try {
                        stopTunnel()
                    } catch (e: Throwable) {
                        Log.e(TAG, "stopping the old VPN tunnel for restart failed", e)
                    }
                    main.post {
                        if (on && !disconnecting && usesVpn(this) && !startTunnel()) {
                            turnOff(this)
                        }
                    }
                }
            }
            return START_STICKY
        }
        if (intent?.action == ACTION_RECONNECT) {
            // New settings: the apps left out of the VPN, or the mode.
            if (on) {
                if (usesVpn(this)) {
                    if (!startTunnel()) turnOff(this)
                } else {
                    stopTunnel()
                }
            }
            return START_STICKY
        }
        startInForeground()
        // Started by turnOn, or again by the system after it ended the
        // process: either way the VPN is on.
        startCore(this, on = true)
        // On already after the button (Connect, which a SetOn would cancel);
        // this turns it on after the system restarted the service.
        if (!mobile.Mobile.isOn()) {
            if (intent == null) {
                mobile.Mobile.setOn(true)
            } else {
                turnOff(this)
                return START_NOT_STICKY
            }
        }
        if (usesVpn(this) && !startTunnel()) {
            turnOff(this)
            return START_NOT_STICKY
        }
        on = true
        offline = reportedDown
        QuickTile.refresh(this)
        ConnectWidget.updateAll(this)
        main.removeCallbacks(watchCountry)
        main.post(watchCountry)
        watchNetwork()
        return START_STICKY
    }

    /** Another VPN took over, or the user ended this one in the settings. */
    override fun onRevoke() {
        CrashReport.note("Android revoked the VPN (another VPN or the system settings)")
        turnOff(this)
    }

    override fun onTrimMemory(level: Int) {
        CrashReport.noteTrim("the VPN service", level)
        super.onTrimMemory(level)
    }

    override fun onLowMemory() {
        CrashReport.note("Android reports low memory in the VPN service")
        super.onLowMemory()
    }

    override fun onDestroy() {
        CrashReport.note("the VPN service is being destroyed")
        destroyed = true
        main.removeCallbacks(watchCountry)
        // A notification posted at the last moment goes too.
        getSystemService(NotificationManager::class.java).cancel(NOTIFICATION_ID)
        stopWatchingNetwork()
        // turnOff() owns tunnel shutdown on the disconnect executor. Calling
        // stopTunnel() again here would make Android's main thread wait on
        // Tun2Socks' synchronized native join, defeating the non-blocking
        // disconnect path. Keep reconnect blocked until both that worker and
        // this service's destruction have completed.
        if (!disconnecting) {
            stopTunnel()
        } else {
            disconnectServiceDestroyed = true
            finishDisconnectIfReady()
        }
        on = false
        connected = false
        QuickTile.refresh(this)
        ConnectWidget.updateAll(this)
        super.onDestroy()
    }

    /** Sets up the VPN interface and runs the tunnel to the core on its device. */
    private fun startTunnel(): Boolean {
        if (prepare(this) != null) {
            // No permission (revoked since): the app asks again.
            Log.w(TAG, "the VPN has no permission")
            return false
        }
        return try {
            // tun.mtu when the user set one, else the app's own.
            val mtu = mobile.Mobile.tunMTU().takeIf { it > 0 } ?: MTU
            val config = mobile.Mobile.tunConfig(mtu)
            val builder = Builder()
                .setSession(getString(R.string.app_name))
                .setMtu(mtu)
                .addAddress("172.19.0.1", 30)
                .addAddress("fdfe:dcba:9876::1", 126)
            // An empty Tunnel Selected Apps list is fail-closed: establish
            // no routes, so even newly installed apps stay outside the VPN.
            if (applyApps(builder)) {
                builder.addRoute("0.0.0.0", 0)
                // The tunnel answers DNS sent here (core/mobile), with
                // addresses that stand for names.
                builder.addDnsServer("172.19.0.2")
                builder.addRoute("::", 0)
            }
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) builder.setMetered(false)
            val tun = builder.establish() ?: return false
            if (!Tun2Socks.start(config, tun)) {
                Log.e(TAG, "the VPN's tunnel did not start")
                return false
            }
            tunnelUpAt = System.currentTimeMillis()
            true
        } catch (e: Throwable) { // An Error too: the native library may not load.
            Log.e(TAG, "the VPN did not start", e)
            Toast.makeText(this, e.message ?: e.toString(), Toast.LENGTH_LONG).show()
            false
        }
    }

    /**
     * Applies the per-app policy. False means Tunnel Selected Apps has no
     * installed selections; the caller then establishes no routes at all.
     */
    private fun applyApps(builder: Builder): Boolean {
        fun each(packages: Set<String>, add: (String) -> Unit) {
            for (pkg in packages) {
                try {
                    add(pkg)
                } catch (e: PackageManager.NameNotFoundException) {
                    // Uninstalled since.
                }
            }
        }
        return when (appMode(this)) {
            MODE_ALL -> {
                builder.addDisallowedApplication(packageName)
                true
            }
            MODE_INCLUDE -> {
                // Android's allow-list keeps every unselected app, including
                // apps installed later, outside the VPN. Vista itself is not
                // in the allow-list, so its core remains outside the tunnel.
                var hasInstalledSelection = false
                each(appSet(this, ONLY) - packageName) {
                    builder.addAllowedApplication(it)
                    hasInstalledSelection = true
                }
                hasInstalledSelection
            }
            else -> {
                // Selected bypass apps connect directly; all others use VPN.
                builder.addDisallowedApplication(packageName)
                each(appSet(this, BYPASS) - packageName) {
                    builder.addDisallowedApplication(it)
                }
                true
            }
        }
    }

    /** When the VPN interface last came up. */
    @Volatile
    private var tunnelUpAt = 0L

    private fun startInForeground() {
        val manager = getSystemService(NotificationManager::class.java)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            // No badge on the app icon: the notification is a state, not a
            // message (Samsung showed a "1"). A channel's badge setting is
            // fixed once created, so the old channel gives way to a new one.
            manager.deleteNotificationChannel(OLD_CHANNEL)
            manager.createNotificationChannel(
                NotificationChannel(CHANNEL, getString(R.string.notification_channel), NotificationManager.IMPORTANCE_LOW)
                    .apply { setShowBadge(false) },
            )
        }
        shownCountry = ""
        shownProxy = ""
        shownSpeed = ""
        val notification = notification("")
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.UPSIDE_DOWN_CAKE) {
            startForeground(NOTIFICATION_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        } else {
            startForeground(NOTIFICATION_ID, notification)
        }
    }

    /**
     * The VPN's notification: the flag and name (in the phone's language) of
     * the country [code] the traffic leaves from, or "Connecting…" while it
     * is unknown; a Stop action.
     */
    private fun notification(code: String): Notification {
        val state = when {
            code == NO_NETWORK -> getString(R.string.notification_no_network)
            code.length == 2 -> "${flag(code)}  ${Locale.Builder().setRegion(code).build().displayCountry}"
            else -> getString(R.string.notification_connecting)
        }
        // The speed beside the place, on the line shown when collapsed; the
        // proxy address (proxy mode) also while connecting, so the user sees
        // it is the proxy, not the VPN.
        val first = if (shownSpeed.isEmpty()) state else "$state  ·  $shownSpeed"
        val baseText = if (shownProxy.isEmpty()) first else "$first\n${getString(R.string.notification_proxy, shownProxy)}"
        val text = baseText
        val open = PendingIntent.getActivity(
            this, 0, Intent(this, MainActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_IMMUTABLE,
        )
        val stop = PendingIntent.getService(
            this, 1, Intent(this, CoreService::class.java).setAction(ACTION_STOP),
            PendingIntent.FLAG_IMMUTABLE,
        )
        val restart = PendingIntent.getService(
            this, 2, Intent(this, CoreService::class.java).setAction(ACTION_RESTART),
            PendingIntent.FLAG_IMMUTABLE,
        )
        val builder = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            Notification.Builder(this, CHANNEL)
        } else {
            @Suppress("DEPRECATION")
            Notification.Builder(this)
        }
        return builder
            .setSmallIcon(R.drawable.ic_stat_logo)
            .setContentTitle(getString(R.string.app_name))
            .setContentText(text)
            .setStyle(Notification.BigTextStyle().bigText(text))
            .setContentIntent(open)
            .setOngoing(true)
            .setOnlyAlertOnce(true)
            .addAction(Notification.Action.Builder(null, getString(R.string.notification_stop), stop).build())
            .addAction(Notification.Action.Builder(null, getString(R.string.notification_restart), restart).build())
            .build()
    }

    companion object {
        const val ACTION_STOP = "com.vista.vpn.STOP"
        private const val ACTION_RECONNECT = "com.vista.vpn.RECONNECT"
        private const val ACTION_RESTART = "com.vista.vpn.RESTART"
        private const val PREFS = "vpn"
        private const val MODE = "app_mode"
        const val MODE_EXCLUDE = "exclude"
        const val MODE_INCLUDE = "include"
        const val MODE_ALL = "all"

        private const val CONNECTION = "connection_mode"

        /** The whole phone goes through the VPN. */
        const val MODE_VPN = "vpn"

        /** No VPN: only apps set up to use the local proxy. */
        const val MODE_PROXY = "proxy"

        private const val NO_NETWORK = "-"

        private const val SHOW_SPEED = "show_speed"
        private const val KILL_SWITCH = "kill_switch"

        // Native tun2socks shutdown joins its worker thread and may take
        // several seconds while active sessions are being torn down. Never
        // run that join on Android's main thread.
        @Volatile
        private var disconnecting = false
        // Reconnect is allowed only after the native tunnel worker has exited
        // and Android has finished destroying the old VPN service instance.
        @Volatile
        private var disconnectWorkerDone = false
        @Volatile
        private var disconnectServiceDestroyed = false

        private fun finishDisconnectIfReady() {
            if (disconnectWorkerDone && disconnectServiceDestroyed) {
                disconnecting = false
                disconnectWorkerDone = false
                disconnectServiceDestroyed = false
            }
        }

        private val disconnectExecutor = Executors.newSingleThreadExecutor { task ->
            Thread(task, "vista-vpn-disconnect").apply { isDaemon = true }
        }
        private val disconnectMain = Handler(Looper.getMainLooper())

        /** Off by default; when enabled, an unexpected tunnel exit keeps the VPN route and drops packets. */
        fun killSwitchEnabled(context: Context): Boolean =
            prefs(context).getBoolean(KILL_SWITCH, true)

        fun setKillSwitchEnabled(context: Context, enabled: Boolean) {
            prefs(context).edit().putBoolean(KILL_SWITCH, enabled).apply()
        }

        /** Whether the notification shows the speed (off unless chosen). */
        fun showSpeed(context: Context) = prefs(context).getBoolean(SHOW_SPEED, false)

        fun setShowSpeed(context: Context, on: Boolean) {
            prefs(context).edit().putBoolean(SHOW_SPEED, on).apply()
        }

        /** "↓ 1.2 MB/s  ↑ 35 KB/s" from the core's "down,up" in bytes per second. */
        fun speedText(downUp: String): String {
            val parts = downUp.split(",")
            val down = parts.getOrNull(0)?.toLongOrNull() ?: 0
            val up = parts.getOrNull(1)?.toLongOrNull() ?: 0
            return "↓ ${rate(down)}  ↑ ${rate(up)}"
        }

        private fun rate(bytes: Long): String = when {
            bytes >= 1024 * 1024 -> String.format(Locale.US, "%.1f MB/s", bytes / 1048576.0)
            bytes >= 1024 -> "${bytes / 1024} KB/s"
            else -> "$bytes B/s"
        }

        fun connectionMode(context: Context): String =
            prefs(context).getString(CONNECTION, MODE_VPN) ?: MODE_VPN

        fun usesVpn(context: Context) = connectionMode(context) != MODE_PROXY

        /** Keeps the mode; a running service switches to it at once. */
        fun setConnectionMode(context: Context, mode: String) {
            prefs(context).edit().putString(CONNECTION, if (mode == MODE_PROXY) MODE_PROXY else MODE_VPN).apply()
            reconnect(context)
        }

        /** Apps left out of the VPN, by the user. */
        const val BYPASS = "bypass_apps"

        /** In MODE_INCLUDE, the only apps that use the VPN. */
        const val ONLY = "only_apps"

        /** The routing region's apps the user unchecked: never added again by themselves. */
        const val DECLINED = "declined_apps"

        /** When the regional app list was last reconciled with installed apps. */
        private const val SUGGESTED_AT = "suggested_at"

        /** Look for newly installed regional apps at most every three days. */
        private const val SUGGEST_EVERY_MS = 3L * 24 * 60 * 60 * 1000

        private fun prefs(context: Context) = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)

        fun appMode(context: Context): String {
            val stored = prefs(context).getString(MODE, MODE_EXCLUDE) ?: MODE_EXCLUDE
            return when (stored) {
                MODE_ALL -> MODE_ALL
                MODE_INCLUDE -> MODE_INCLUDE
                else -> MODE_EXCLUDE
            }
        }

        fun appSet(context: Context, key: String): Set<String> = prefs(context).getStringSet(key, emptySet()) ?: emptySet()

        /**
         * Records only Android routing counts and connection mode in the core
         * log. Package names and the user's app choices are never written.
         */
        fun noteSettings(context: Context) {
            try {
                val apps = when (appMode(context)) {
                    MODE_ALL -> "all"
                    MODE_INCLUDE -> "only(${appSet(context, ONLY).size})"
                    else -> "bypass(${appSet(context, BYPASS).size})"
                }
                val power = context.getSystemService(PowerManager::class.java)
                val battery = if (
                    power?.isIgnoringBatteryOptimizations(context.packageName) == true
                ) "unrestricted" else "optimized"
                CrashReport.note(
                    "settings mode=${connectionMode(context)} apps=$apps battery=$battery"
                )
            } catch (_: Throwable) {
            }
        }

        /** Whether the user has made an app-routing choice before. */
        fun hasAppChoice(context: Context) = prefs(context).contains(BYPASS)

        /**
         * Reconciles the region's suggested direct apps with those installed.
         * A user-unchecked suggestion stays declined until manually restored
         * or the "Suggested apps" button is pressed.
         */
        fun suggest(context: Context, force: Boolean = false): Boolean {
            val p = prefs(context)
            val now = System.currentTimeMillis()
            if (!force && now - p.getLong(SUGGESTED_AT, 0) < SUGGEST_EVERY_MS) return false
            val region = regionAppList().toSet()
            if (region.isEmpty()) return false
            val installed = installedPackages(context)
            val before = appSet(context, BYPASS)
            var declined = appSet(context, DECLINED)
            if (!p.contains(SUGGESTED_AT) && p.contains(BYPASS)) {
                declined = declined + (region intersect installed) - before
            }
            val after = before - (region - installed) + ((region intersect installed) - declined)
            p.edit()
                .putStringSet(BYPASS, after)
                .putStringSet(DECLINED, declined)
                .putLong(SUGGESTED_AT, now)
                .apply()
            return after != before
        }

        /** Packages installed on the phone, including apps without launchers. */
        private fun installedPackages(context: Context): Set<String> {
            @Suppress("DEPRECATION")
            return context.packageManager.getInstalledApplications(0).map { it.packageName }.toSet()
        }

        /** Region-specific apps the core currently recommends to connect directly. */
        fun regionAppList(): List<String> =
            if (mobile.Mobile.running()) mobile.Mobile.directApps().lines().filter { it.isNotBlank() } else emptyList()

        /** Keeps the app choice: the mode and the sets. */
        fun setAppRouting(context: Context, mode: String, sets: Map<String, Set<String>>) {
            val safeMode = when (mode) {
                MODE_ALL -> MODE_ALL
                MODE_INCLUDE -> MODE_INCLUDE
                else -> MODE_EXCLUDE
            }
            val edit = prefs(context).edit().putString(MODE, safeMode)
            for ((key, packages) in sets) edit.putStringSet(key, packages)
            edit.apply()
        }

        /** Changes only the active routing mode; saved app selections are untouched. */
        fun setAppRoutingMode(context: Context, mode: String): Boolean {
            if (mode !in setOf(MODE_ALL, MODE_EXCLUDE, MODE_INCLUDE)) return false
            prefs(context).edit().putString(MODE, mode).apply()
            reconnect(context)
            return true
        }

        /** Sets the VPN interface up again, if on, with the current settings. */
        fun reconnect(context: Context) {
            if (!on) return
            context.startService(Intent(context, CoreService::class.java).setAction(ACTION_RECONNECT))
        }
        private const val CHANNEL = "status"
        private const val OLD_CHANNEL = "core"
        private const val NOTIFICATION_ID = 1
        private const val TAG = "CoreService"

        private const val COUNTRY_POLL_MS = 3000L
        private const val SPEED_POLL_MS = 2000L

        /** A country's flag emoji: its code in regional indicator letters. */
        fun flag(code: String): String =
            code.uppercase().filter { it in 'A'..'Z' }
                .map { String(Character.toChars(0x1F1E6 + (it - 'A'))) }
                .joinToString("")

        /** The VPN interface's MTU, which the tunnel gets too. */
        private const val MTU = 1500

        /** The core was last told that no network is connected. */
        @Volatile
        private var reportedDown = false

        /** The VPN is on: the service runs. */
        @Volatile
        var on = false
            private set

        /**
         * On and through: the exit country is known (the notification shows
         * it). On but not [connected] is "Connecting…", for the widget.
         */
        @Volatile
        var connected = false
            private set

        /** The core's data folder: accounts, settings, logs, the local token. */
        fun dataDir(context: Context): File = File(context.filesDir, "core")

        /**
         * Turns the proxy on, and in VPN mode the VPN. For the VPN the user
         * must have given the permission ([VpnService.prepare] returns
         * null). It throws when Android does
         * not let the service start now (from the background on Android 12
         * and later).
         */
        @Synchronized
        fun turnOn(context: Context) {
            check(!disconnecting) { "VPN is still disconnecting; try again in a moment" }
            val intent = Intent(context, CoreService::class.java)
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                context.startForegroundService(intent)
            } else {
                context.startService(intent)
            }
            startCore(context, on = true)
            // The core owns the connection and any retries.
            mobile.Mobile.connect()
            on = true
            connected = false
            QuickTile.refresh(context)
            ConnectWidget.updateAll(context)
        }

        /** Ends the VPN's tunnel and its device, and the core's side of it. */
        @Synchronized
        private fun stopTunnel() {
            try {
                Tun2Socks.stop()
            } finally {
                // Release the Go core's TUN device even if native worker
                // shutdown reports an error.
                mobile.Mobile.stopTun()
            }
        }

        /** Turns the VPN and the proxy off; the core keeps its API. */
        @Synchronized
        fun turnOff(context: Context) {
            if (disconnecting) return

            // Publish the off state and stop the proxy engine first. SetOn
            // cancels Aether startup and tells the supervisor to close the
            // proxy listener immediately; do not make that wait for the
            // native tun2socks worker to finish joining its sessions.
            on = false
            connected = false
            disconnecting = true
            disconnectWorkerDone = false
            disconnectServiceDestroyed = false
            val app = context.applicationContext

            // TProxyStopService joins a native worker. Running it on the
            // main thread kept Flutter's MethodChannel call pending and left
            // the button stuck on "Disconnecting" for the whole join.
            disconnectExecutor.execute {
                try {
                    // Keep core shutdown ordered after any in-flight Restart.
                    if (mobile.Mobile.running()) mobile.Mobile.setOn(false)
                } catch (e: Throwable) {
                    Log.e(TAG, "turning the VPN core off failed", e)
                }
                try {
                    // Native TUN cleanup must still run if SetOn failed.
                    stopTunnel()
                } catch (e: Throwable) {
                    Log.e(TAG, "stopping the VPN tunnel failed", e)
                } finally {
                    disconnectMain.post {
                        disconnectWorkerDone = true
                        if (!on) {
                            val stopped = app.stopService(Intent(app, CoreService::class.java))
                            if (!stopped) disconnectServiceDestroyed = true
                        } else {
                            disconnectServiceDestroyed = true
                        }
                        finishDisconnectIfReady()
                        QuickTile.refresh(app)
                        ConnectWidget.updateAll(app)
                    }
                }
            }

            // The UI and system surfaces reflect the off state without
            // waiting for native cleanup; traffic is already fail-closed
            // because the core was switched off above.
            QuickTile.refresh(context)
            ConnectWidget.updateAll(context)
        }

        /** Starts the core, with the proxy [on] or off, if it does not run. */
        @Synchronized
        fun startCore(context: Context, on: Boolean): String? {
            CrashReport.install(context)
            if (mobile.Mobile.running()) return null
            CrashReport.collectExits(context)
            CrashReport.collectLog(context)
            if ((context.applicationInfo.flags and ApplicationInfo.FLAG_DEBUGGABLE) != 0) {
                importFromComputer(context)
            } else {
                // Shared storage is writable by other apps on older Android:
                // a release build never takes data from there.
                File(context.getExternalFilesDir(null), "import").takeIf { it.exists() }?.deleteRecursively()
            }
            try {
                // Android extracts libaether.so into this app-private native library directory.
                // The Go core receives the exact path; it does not search shared storage.
                // Go may default to UTC on Android; keep daily usage and log dates in the phone's zone.
                java.util.TimeZone.getDefault().let {
                    mobile.Mobile.setTimeZone(it.id, it.getOffset(System.currentTimeMillis()) / 1000)
                }
                val aetherBinary = File(context.applicationInfo.nativeLibraryDir, "libaether.so")
                mobile.Mobile.setAetherBinaryPath(if (aetherBinary.isFile) aetherBinary.absolutePath else "")
                mobile.Mobile.start(dataDir(context).absolutePath, on)
                CrashReport.noteDevice(context)
                noteSettings(context)
                return null
            } catch (e: Exception) {
                Log.e(TAG, "the core did not start", e)
                return e.message ?: e.javaClass.simpleName
            }
        }

        /**
         * Takes a data folder copied from the computer (adb push to the
         * app's external files dir, `import/`): the accounts and the core's
         * settings, so the phone needs no new sign-in. A development aid in
         * debug builds only, until the app has its own export and import;
         * the copy is deleted.
         */
        private fun importFromComputer(context: Context) {
            val source = File(context.getExternalFilesDir(null), "import")
            if (!source.isDirectory) return
            val target = dataDir(context).apply { mkdirs() }
            try {
                for (name in listOf("config.json", "state.json", "selection.json")) {
                    val file = File(source, name)
                    if (file.isFile) file.copyTo(File(target, name), overwrite = true)
                }
                File(source, "accounts").takeIf { it.isDirectory }
                    ?.copyRecursively(File(target, "accounts"), overwrite = true)
                Log.i(TAG, "imported the data copied from the computer")
            } catch (e: Exception) {
                Log.e(TAG, "the import failed", e)
            } finally {
                source.deleteRecursively()
            }
        }

        @Synchronized
        fun stopCore() {
            if (disconnecting) {
                // MainActivity can finish immediately after turnOff() has
                // queued native tunnel cleanup. Do not stop the Go daemon
                // concurrently with that worker: queue the final core stop
                // behind it on the same single-thread executor.
                disconnectExecutor.execute {
                    Tun2Socks.stop()
                    if (mobile.Mobile.running()) mobile.Mobile.stop()
                }
                return
            }
            Tun2Socks.stop()
            if (mobile.Mobile.running()) mobile.Mobile.stop()
        }
    }
}
