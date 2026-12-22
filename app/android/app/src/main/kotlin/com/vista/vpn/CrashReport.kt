package com.vista.vpn

import android.app.ActivityManager
import android.app.ApplicationExitInfo
import android.content.Context
import android.os.Build
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileOutputStream
import java.io.InputStream
import java.io.RandomAccessFile
import java.io.PrintWriter
import java.io.StringWriter
import java.text.SimpleDateFormat
import java.util.Date
import java.util.Locale

/**
 * Preserves Android process-exit details for the next core log. Reports stay
 * in this app's private files directory and are never uploaded automatically.
 */
object CrashReport {
    private const val FILE = "crash-app.txt"
    private const val PREFS = "crash_report"
    private const val SEEN = "last_exit"
    private const val MAX_REPORT_BYTES = 512 * 1024
    private const val MAX_TRACE_BYTES = 1024 * 1024
    private val USER_CLEANS = listOf("SwipeUpClean", "OneKeyClean")
    @Volatile private var installed = false

    @Synchronized
    fun install(context: Context) {
        if (installed) return
        installed = true
        val app = context.applicationContext
        val previous = Thread.getDefaultUncaughtExceptionHandler()
        Thread.setDefaultUncaughtExceptionHandler { thread, error ->
            try {
                val trace = StringWriter().also { error.printStackTrace(PrintWriter(it)) }
                append(app, "uncaught exception in thread ${thread.name} at ${now()}\n$trace")
            } catch (_: Throwable) {
            }
            previous?.uncaughtException(thread, error)
        }
    }

    /** Collects crashes, ANRs and abnormal process exits since the last start. */
    fun collectExits(context: Context) {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.R) return
        try {
            val am = context.getSystemService(ActivityManager::class.java) ?: return
            val prefs = context.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            val seen = prefs.getLong(SEEN, 0L)
            val exits = am.getHistoricalProcessExitReasons(context.packageName, 0, 5)
                .filter { it.timestamp > seen }
                .sortedBy { it.timestamp }
            if (exits.isEmpty()) return
            prefs.edit().putLong(SEEN, exits.last().timestamp).apply()
            val report = StringBuilder()
            for (exit in exits) {
                if (notACrash(exit)) continue
                report.append("process exit at ${time(exit.timestamp)}: ${reason(exit.reason)}")
                    .append(" status=${exit.status} importance=${exit.importance}")
                    .append(" pss=${exit.pss}kB rss=${exit.rss}kB")
                    .append(" android=${Build.VERSION.SDK_INT} device=${Build.MANUFACTURER} ${Build.MODEL}\n")
                exit.description?.let { report.append("description: $it\n") }
                if (exit.reason == ApplicationExitInfo.REASON_ANR ||
                    exit.reason == ApplicationExitInfo.REASON_CRASH_NATIVE
                ) {
                    trace(exit)?.let { report.append(it) }
                }
            }
            if (report.isNotEmpty()) append(context, report.toString())
        } catch (e: Throwable) {
            append(context, "reading Android process exit reasons failed: $e\n")
        }
    }

    private fun notACrash(exit: ApplicationExitInfo): Boolean =
        exit.reason == ApplicationExitInfo.REASON_USER_REQUESTED ||
            exit.reason == ApplicationExitInfo.REASON_USER_STOPPED ||
            exit.reason == ApplicationExitInfo.REASON_PACKAGE_UPDATED

    fun note(message: String) {
        try {
            if (mobile.Mobile.running()) mobile.Mobile.note(message)
        } catch (_: Throwable) {
        }
    }

    fun noteDevice(context: Context) {
        try {
            val am = context.getSystemService(ActivityManager::class.java)
            val mem = ActivityManager.MemoryInfo().also { am?.getMemoryInfo(it) }
            val info = context.packageManager.getPackageInfo(context.packageName, 0)
            @Suppress("DEPRECATION")
            val code = if (Build.VERSION.SDK_INT >= 28) info.longVersionCode else info.versionCode.toLong()
            note(
                "device ${Build.MANUFACTURER} ${Build.MODEL} android=${Build.VERSION.RELEASE} sdk=${Build.VERSION.SDK_INT}" +
                    " abi=${Build.SUPPORTED_ABIS.firstOrNull()} ram=${mem.totalMem shr 20}MB" +
                    " free=${mem.availMem shr 20}MB low_ram=${am?.isLowRamDevice} app=${info.versionName} ($code)",
            )
        } catch (_: Throwable) {
        }
    }

    fun noteTrim(where: String, level: Int) {
        val name = when (level) {
            5 -> "running moderate"
            10 -> "running low"
            15 -> "running critical"
            20 -> "ui hidden"
            40 -> "background"
            60 -> "moderate"
            80 -> "complete"
            else -> "level $level"
        }
        if (level != 20) note("Android memory warning in $where: $name")
    }

    private fun trace(exit: ApplicationExitInfo): String? {
        val bytes = try {
            exit.traceInputStream?.use { readAtMost(it, MAX_TRACE_BYTES) }
        } catch (_: Throwable) {
            null
        } ?: return null
        if (exit.reason == ApplicationExitInfo.REASON_ANR) {
            return String(bytes, Charsets.UTF_8).lines().take(150).joinToString("\n", postfix = "\n")
        }
        val strings = mutableListOf<String>()
        val run = StringBuilder()
        for (b in bytes) {
            val c = b.toInt() and 0xff
            if (c in 0x20..0x7e) run.append(c.toChar())
            else {
                if (run.length >= 6) strings.add(run.toString())
                run.setLength(0)
            }
        }
        if (run.length >= 6) strings.add(run.toString())
        return strings.distinct().take(150).joinToString("\n", prefix = "tombstone strings:\n", postfix = "\n")
    }

    private fun reason(code: Int): String = when (code) {
        ApplicationExitInfo.REASON_ANR -> "ANR"
        ApplicationExitInfo.REASON_CRASH -> "crash (Java)"
        ApplicationExitInfo.REASON_CRASH_NATIVE -> "crash (native)"
        ApplicationExitInfo.REASON_DEPENDENCY_DIED -> "dependency died"
        ApplicationExitInfo.REASON_EXCESSIVE_RESOURCE_USAGE -> "excessive resource usage"
        ApplicationExitInfo.REASON_EXIT_SELF -> "exit self"
        ApplicationExitInfo.REASON_INITIALIZATION_FAILURE -> "initialization failure"
        ApplicationExitInfo.REASON_LOW_MEMORY -> "low memory"
        ApplicationExitInfo.REASON_OTHER -> "other"
        ApplicationExitInfo.REASON_FREEZER -> "freezer"
        ApplicationExitInfo.REASON_PACKAGE_STATE_CHANGE -> "package state change"
        ApplicationExitInfo.REASON_PACKAGE_UPDATED -> "package updated"
        ApplicationExitInfo.REASON_PERMISSION_CHANGE -> "permission change"
        ApplicationExitInfo.REASON_SIGNALED -> "signaled"
        ApplicationExitInfo.REASON_USER_STOPPED -> "user stopped"
        else -> "reason $code"
    }

    // Android's ANR/tombstone streams can be much larger than the useful
    // excerpt. Bound reads so crash collection cannot cause another OOM.
    private fun readAtMost(input: InputStream, limit: Int): ByteArray {
        val output = ByteArrayOutputStream(minOf(limit, 8192))
        val buffer = ByteArray(8192)
        var remaining = limit
        while (remaining > 0) {
            val count = input.read(buffer, 0, minOf(buffer.size, remaining))
            if (count <= 0) break
            output.write(buffer, 0, count)
            remaining -= count
        }
        return output.toByteArray()
    }

    // Keep only the newest half-megabyte. Crash/ANR reports are private local
    // diagnostics, but repeated launches must not grow the app's data forever.
    @Synchronized
    private fun append(context: Context, text: String) {
        val dir = CoreService.dataDir(context).apply { mkdirs() }
        val file = File(dir, FILE)
        val encoded = text.toByteArray(Charsets.UTF_8)
        val incoming = encoded.copyOfRange(
            (encoded.size - MAX_REPORT_BYTES).coerceAtLeast(0),
            encoded.size,
        )
        val keep = (MAX_REPORT_BYTES - incoming.size).coerceAtLeast(0)
        val previous = if (keep > 0 && file.isFile) {
            RandomAccessFile(file, "r").use { input ->
                val start = (input.length() - keep).coerceAtLeast(0)
                input.seek(start)
                ByteArray((input.length() - start).toInt()).also(input::readFully)
            }
        } else {
            byteArrayOf()
        }
        val combined = ByteArray(previous.size + incoming.size)
        previous.copyInto(combined, destinationOffset = 0)
        incoming.copyInto(combined, destinationOffset = previous.size)
        val start = (combined.size - MAX_REPORT_BYTES).coerceAtLeast(0)
        val bounded = combined.copyOfRange(start, combined.size)
        FileOutputStream(file, false).use { it.write(bounded) }
    }

    private fun now() = time(System.currentTimeMillis())
    private fun time(ms: Long) = SimpleDateFormat("yyyy-MM-dd HH:mm:ss", Locale.US).format(Date(ms))
}
