package id.flowcbt.exam

import android.Manifest
import android.annotation.SuppressLint
import android.content.Context
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.view.ViewGroup
import android.webkit.PermissionRequest
import android.webkit.SslErrorHandler
import android.webkit.WebChromeClient
import android.webkit.WebResourceRequest
import android.webkit.WebSettings
import android.webkit.WebView
import android.webkit.WebViewClient
import androidx.activity.compose.BackHandler
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.viewinterop.AndroidView
import androidx.core.content.ContextCompat
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner

@SuppressLint("SetJavaScriptEnabled")
@Composable
fun WebViewScreen(
    active: Boolean,
    onOpenDeviceCheck: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    val allowedHost = remember { Uri.parse(BuildConfig.FLOWCBT_BASE_URL).host?.lowercase().orEmpty() }
    val entryUrl = remember { BuildConfig.FLOWCBT_BASE_URL.trimEnd('/') + "/s/login" }
    val webViewRef = remember { mutableStateOf<WebView?>(null) }
    var pendingPermission by remember { mutableStateOf<PermissionRequest?>(null) }

    val cameraLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.RequestPermission(),
    ) { granted ->
        val request = pendingPermission
        pendingPermission = null
        if (request != null) {
            if (granted) request.grant(request.resources) else request.deny()
        }
    }

    BackHandler(enabled = active) {
        val web = webViewRef.value
        if (web != null && web.canGoBack()) {
            web.goBack()
        } else {
            (context as? android.app.Activity)?.finish()
        }
    }

    AndroidView(
        modifier = modifier,
        factory = { ctx ->
            WebView(ctx).apply {
                layoutParams = ViewGroup.LayoutParams(
                    ViewGroup.LayoutParams.MATCH_PARENT,
                    ViewGroup.LayoutParams.MATCH_PARENT,
                )
                setBackgroundColor(android.graphics.Color.WHITE)
                WebView.setWebContentsDebuggingEnabled(false)
                settings.apply {
                    javaScriptEnabled = true
                    domStorageEnabled = true
                    databaseEnabled = true
                    mixedContentMode = WebSettings.MIXED_CONTENT_NEVER_ALLOW
                    allowFileAccess = false
                    allowContentAccess = false
                    javaScriptCanOpenWindowsAutomatically = false
                    setSupportMultipleWindows(false)
                    mediaPlaybackRequiresUserGesture = false
                    cacheMode = WebSettings.LOAD_DEFAULT
                    userAgentString = "$userAgentString FlowCBTAndroid/${BuildConfig.VERSION_NAME}"
                    if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                        safeBrowsingEnabled = true
                    }
                }
                addJavascriptInterface(
                    NativeBridge(ctx.applicationContext) { onOpenDeviceCheck() },
                    "FlowCBTNative",
                )
                webViewClient = object : WebViewClient() {
                    override fun shouldOverrideUrlLoading(view: WebView?, request: WebResourceRequest?): Boolean {
                        val url = request?.url ?: return true
                        val host = url.host?.lowercase()
                        // Hanya izinkan navigasi HTTPS ke domain FlowCBT yang dikonfigurasi.
                        return url.scheme != "https" || host != allowedHost
                    }

                    override fun onReceivedSslError(view: WebView?, handler: SslErrorHandler?, error: android.net.http.SslError?) {
                        handler?.cancel()
                    }
                }
                webChromeClient = object : WebChromeClient() {
                    override fun onPermissionRequest(request: PermissionRequest?) {
                        if (request == null) return
                        val originHost = request.origin?.host?.lowercase()
                        val wantsVideo = request.resources.contains(PermissionRequest.RESOURCE_VIDEO_CAPTURE)
                        if (originHost != allowedHost || !wantsVideo) {
                            request.deny()
                            return
                        }
                        val granted = ContextCompat.checkSelfPermission(
                            ctx,
                            Manifest.permission.CAMERA,
                        ) == PackageManager.PERMISSION_GRANTED
                        if (granted) {
                            request.grant(request.resources)
                        } else {
                            pendingPermission?.deny()
                            pendingPermission = request
                            cameraLauncher.launch(Manifest.permission.CAMERA)
                        }
                    }
                }
                loadUrl(entryUrl)
                webViewRef.value = this
            }
        },
    )

    // Laporkan keluar/masuk aplikasi ke konten ujian (blur/focus) agar
    // anti-cheat sisi server tetap menerima sinyal saat WebView di-background.
    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner) {
        val observer = LifecycleEventObserver { _, event ->
            when (event) {
                Lifecycle.Event.ON_PAUSE -> webViewRef.value?.evaluateJavascript(
                    "window.dispatchEvent(new Event('blur'))",
                    null,
                )
                Lifecycle.Event.ON_RESUME -> webViewRef.value?.evaluateJavascript(
                    "window.dispatchEvent(new Event('focus'))",
                    null,
                )
                else -> Unit
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    DisposableEffect(Unit) {
        onDispose {
            pendingPermission?.deny()
            pendingPermission = null
            webViewRef.value?.apply {
                stopLoading()
                removeJavascriptInterface("FlowCBTNative")
                destroy()
            }
            webViewRef.value = null
        }
    }
}
