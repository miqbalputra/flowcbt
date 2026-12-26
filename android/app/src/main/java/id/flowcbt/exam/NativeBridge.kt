package id.flowcbt.exam

import android.content.Context
import android.os.Handler
import android.os.Looper
import android.webkit.JavascriptInterface

/** Jembatan JS native: hanya status boolean perangkat dan aksi buka layar cek. */
class NativeBridge(
    private val context: Context,
    private val onOpenDeviceCheck: () -> Unit,
) {
    private val main = Handler(Looper.getMainLooper())

    @JavascriptInterface
    fun getDeviceStatus(): String = DeviceReadiness.evaluate(context).toJson()

    @JavascriptInterface
    fun getAppVersion(): String = BuildConfig.VERSION_NAME

    @JavascriptInterface
    fun openDeviceCheck() {
        main.post { onOpenDeviceCheck() }
    }
}
