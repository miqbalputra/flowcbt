package id.flowcbt.exam

import android.Manifest
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.provider.Settings
import android.view.WindowManager
import android.widget.Toast
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.safeDrawingPadding
import androidx.compose.foundation.layout.size
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner

class MainActivity : ComponentActivity() {
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // Cegah screenshot/rekaman layar selama aplikasi ujian terbuka.
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        setContent {
            FlowCBTTheme {
                FlowCBTExamApp()
            }
        }
    }
}

@Composable
private fun FlowCBTExamApp() {
    val context = LocalContext.current
    val lifecycleOwner = LocalLifecycleOwner.current
    var status by remember { mutableStateOf(DeviceReadiness.evaluate(context)) }
    var showCheck by remember { mutableStateOf(true) }
    var hasOpenedWeb by remember { mutableStateOf(false) }

    val locationLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestMultiplePermissions(),
    ) {
        status = DeviceReadiness.evaluate(context)
    }
    val bluetoothLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) {
        status = DeviceReadiness.evaluate(context)
    }

    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_RESUME) {
                status = DeviceReadiness.evaluate(context)
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    fun toast(message: String) {
        Toast.makeText(context, message, Toast.LENGTH_SHORT).show()
    }

    fun requestLocation() {
        locationLauncher.launch(
            arrayOf(
                Manifest.permission.ACCESS_FINE_LOCATION,
                Manifest.permission.ACCESS_COARSE_LOCATION,
            ),
        )
    }

    fun recheck() {
        val fresh = DeviceReadiness.evaluate(context)
        status = fresh
        when {
            !DeviceReadiness.hasLocationPermission(context) -> requestLocation()
            !fresh.usageAccess -> openFlowSettings(context, "usage")
            !fresh.dndAccess -> openFlowSettings(context, "dnd")
            !fresh.gpsEnabled -> openFlowSettings(context, "gps")
            fresh.ready -> toast("Semua pengaturan wajib sudah sesuai.")
            else -> toast("Periksa kembali status perangkat.")
        }
    }

    fun openSettings(key: String) {
        when (key) {
            "location" -> if (!DeviceReadiness.hasLocationPermission(context)) {
                requestLocation()
            } else {
                openFlowSettings(context, "gps")
            }
            "bluetooth" -> if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.S &&
                !DeviceReadiness.hasBluetoothPermission(context)
            ) {
                bluetoothLauncher.launch(Manifest.permission.BLUETOOTH_CONNECT)
            } else {
                openFlowSettings(context, "bluetooth")
            }
            "root" -> toast("Status root tidak dapat diubah dari pengaturan aplikasi.")
            else -> openFlowSettings(context, key)
        }
    }

    Box(
        modifier = Modifier
            .fillMaxSize()
            .background(Color(0xFFF3F6FA)),
    ) {
        Box(modifier = Modifier.fillMaxSize().safeDrawingPadding()) {
            if (hasOpenedWeb) {
                WebViewScreen(
                    active = !showCheck,
                    onOpenDeviceCheck = {
                        status = DeviceReadiness.evaluate(context)
                        showCheck = true
                    },
                    modifier = if (showCheck) Modifier.size(1.dp) else Modifier.fillMaxSize(),
                )
            }
            if (showCheck) {
                DeviceCheckScreen(
                    status = status,
                    onRecheck = { recheck() },
                    onOpenSettings = { key -> openSettings(key) },
                    onContinue = {
                        val fresh = DeviceReadiness.evaluate(context)
                        status = fresh
                        if (fresh.ready) {
                            hasOpenedWeb = true
                            showCheck = false
                        } else {
                            toast("Lengkapi status perangkat yang wajib terlebih dahulu.")
                        }
                    },
                )
            }
        }
    }
}

private fun openFlowSettings(context: Context, key: String) {
    val intent = when (key) {
        "usage" -> Intent(Settings.ACTION_USAGE_ACCESS_SETTINGS)
        "dnd" -> Intent(Settings.ACTION_NOTIFICATION_POLICY_ACCESS_SETTINGS)
        "gps" -> Intent(Settings.ACTION_LOCATION_SOURCE_SETTINGS)
        "location" -> Intent(Settings.ACTION_LOCATION_SOURCE_SETTINGS)
        "bluetooth" -> Intent(Settings.ACTION_BLUETOOTH_SETTINGS)
        "autorotate" -> Intent(Settings.ACTION_DISPLAY_SETTINGS)
        "silent" -> Intent(Settings.ACTION_SOUND_SETTINGS)
        "app" -> Intent(
            Settings.ACTION_APPLICATION_DETAILS_SETTINGS,
            Uri.parse("package:${context.packageName}"),
        )
        else -> Intent(Settings.ACTION_SETTINGS)
    }
    try {
        context.startActivity(intent)
    } catch (_: Throwable) {
        runCatching {
            context.startActivity(
                Intent(Settings.ACTION_APPLICATION_DETAILS_SETTINGS, Uri.parse("package:${context.packageName}")),
            )
        }
    }
}
