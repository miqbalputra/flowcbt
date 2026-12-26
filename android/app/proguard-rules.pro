# Bridge JavaScript native tidak boleh dihapus/di-obfuscate.
-keepclassmembers class id.flowcbt.exam.NativeBridge {
    @android.webkit.JavascriptInterface <methods>;
}
-keep class id.flowcbt.exam.NativeBridge { *; }
