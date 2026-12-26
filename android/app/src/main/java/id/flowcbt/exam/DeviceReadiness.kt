package id.flowcbt.exam

import android.Manifest
import android.app.AppOpsManager
import android.app.NotificationManager
import android.bluetooth.BluetoothManager
import android.content.Context
import android.content.pm.PackageManager
import android.location.LocationManager
import android.media.AudioManager
import android.os.Build
import android.os.Process
import android.provider.Settings
import androidx.core.content.ContextCompat
import org.json.JSONObject
import java.io.File

data class DeviceStatus(
    val appVersion: String,
    val usageAccess: Boolean,
    val dndAccess: Boolean,
    val locationPermission: Boolean,
    val gpsEnabled: Boolean,
    val bluetoothEnabled: Boolean,
    val autoRotateEnabled: Boolean,
    val silentOrVibrate: Boolean,
    val rootDetected: Boolean,
    val mockLocation: Boolean,
) {
    /** Syarat wajib default: Usage Access, DND, izin lokasi, GPS aktif, tidak root. */
    val ready: Boolean
        get() = usageAccess && dndAccess && locationPermission && gpsEnabled && !rootDetected

    fun toJson(): String = JSONObject()
        .put("app_version", appVersion)
        .put("usage_access", usageAccess)
        .put("dnd_access", dndAccess)
        .put("location_permission", locationPermission)
        .put("gps_enabled", gpsEnabled)
        .put("bluetooth_enabled", bluetoothEnabled)
        .put("auto_rotate_enabled", autoRotateEnabled)
        .put("silent_or_vibrate", silentOrVibrate)
        .put("root_detected", rootDetected)
        .put("mock_location", mockLocation)
        .put("ready", ready)
        .toString()
}

object DeviceReadiness {
    fun evaluate(context: Context): DeviceStatus = DeviceStatus(
        appVersion = BuildConfig.VERSION_NAME,
        usageAccess = hasUsageAccess(context),
        dndAccess = hasDndAccess(context),
        locationPermission = hasLocationPermission(context),
        gpsEnabled = isGpsEnabled(context),
        bluetoothEnabled = isBluetoothEnabled(context),
        autoRotateEnabled = isAutoRotateEnabled(context),
        silentOrVibrate = isSilentOrVibrate(context),
        rootDetected = isRootDetected(),
        mockLocation = isMockLocationEnabled(context),
    )

    fun hasLocationPermission(context: Context): Boolean {
        val fine = ContextCompat.checkSelfPermission(context, Manifest.permission.ACCESS_FINE_LOCATION) ==
            PackageManager.PERMISSION_GRANTED
        val coarse = ContextCompat.checkSelfPermission(context, Manifest.permission.ACCESS_COARSE_LOCATION) ==
            PackageManager.PERMISSION_GRANTED
        return fine || coarse
    }

    fun hasBluetoothPermission(context: Context): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.S) return true
        return ContextCompat.checkSelfPermission(context, Manifest.permission.BLUETOOTH_CONNECT) ==
            PackageManager.PERMISSION_GRANTED
    }

    @Suppress("DEPRECATION")
    fun hasUsageAccess(context: Context): Boolean {
        return try {
            val appOps = context.getSystemService(Context.APP_OPS_SERVICE) as AppOpsManager
            val mode = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                appOps.unsafeCheckOpNoThrow(
                    AppOpsManager.OPSTR_GET_USAGE_STATS,
                    Process.myUid(),
                    context.packageName,
                )
            } else {
                appOps.checkOpNoThrow(
                    AppOpsManager.OPSTR_GET_USAGE_STATS,
                    Process.myUid(),
                    context.packageName,
                )
            }
            mode == AppOpsManager.MODE_ALLOWED
        } catch (_: Throwable) {
            false
        }
    }

    fun hasDndAccess(context: Context): Boolean {
        return try {
            val nm = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
            nm.isNotificationPolicyAccessGranted
        } catch (_: Throwable) {
            false
        }
    }

    fun isGpsEnabled(context: Context): Boolean {
        return try {
            val lm = context.getSystemService(Context.LOCATION_SERVICE) as LocationManager
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.P) {
                lm.isLocationEnabled
            } else {
                lm.isProviderEnabled(LocationManager.GPS_PROVIDER) ||
                    lm.isProviderEnabled(LocationManager.NETWORK_PROVIDER)
            }
        } catch (_: Throwable) {
            false
        }
    }

    fun isBluetoothEnabled(context: Context): Boolean {
        return try {
            val manager = context.getSystemService(Context.BLUETOOTH_SERVICE) as BluetoothManager
            val adapter = manager.adapter ?: return false
            if (!hasBluetoothPermission(context)) return false
            adapter.isEnabled
        } catch (_: Throwable) {
            false
        }
    }

    fun isAutoRotateEnabled(context: Context): Boolean {
        return try {
            Settings.System.getInt(context.contentResolver, Settings.System.ACCELEROMETER_ROTATION, 0) == 1
        } catch (_: Throwable) {
            false
        }
    }

    fun isSilentOrVibrate(context: Context): Boolean {
        return try {
            val audio = context.getSystemService(Context.AUDIO_SERVICE) as AudioManager
            audio.ringerMode != AudioManager.RINGER_MODE_NORMAL
        } catch (_: Throwable) {
            false
        }
    }

    @Suppress("DEPRECATION")
    fun isMockLocationEnabled(context: Context): Boolean {
        return try {
            Settings.Secure.getInt(context.contentResolver, Settings.Secure.ALLOW_MOCK_LOCATION, 0) != 0
        } catch (_: Throwable) {
            false
        }
    }

    /** Deteksi heuristik root; ini sinyal risiko, bukan jaminan anti-tamper. */
    fun isRootDetected(): Boolean {
        if (Build.TAGS?.contains("test-keys") == true) return true
        val paths = listOf(
            "/system/app/Superuser.apk",
            "/sbin/su",
            "/system/bin/su",
            "/system/xbin/su",
            "/data/local/xbin/su",
            "/data/local/bin/su",
            "/system/sd/xbin/su",
            "/system/bin/failsafe/su",
            "/data/local/su",
            "/su/bin/su",
            "/data/adb/magisk",
            "/sbin/.magisk",
            "/system/xbin/busybox",
        )
        return paths.any { path ->
            try {
                File(path).exists()
            } catch (_: Throwable) {
                false
            }
        }
    }
}
