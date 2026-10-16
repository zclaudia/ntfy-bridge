package com.zhvala.ntfybridge

import android.annotation.SuppressLint
import android.app.Activity
import android.graphics.Color
import android.os.Build
import android.os.Bundle
import android.view.Gravity
import android.view.View
import android.view.WindowInsets
import android.webkit.WebChromeClient
import android.webkit.WebResourceError
import android.webkit.WebResourceRequest
import android.webkit.WebView
import android.webkit.WebViewClient
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView

/**
 * Thin launcher shell for the console page the daemon serves at
 * http://127.0.0.1:9595/ — all logic lives in that page, this activity
 * only hosts the WebView and explains when the daemon is unreachable.
 */
class MainActivity : Activity() {

    companion object {
        private const val CONSOLE_URL = "http://127.0.0.1:9595/"
        private const val BG_COLOR = 0xFF0F1115.toInt()
    }

    private lateinit var webView: WebView

    @SuppressLint("SetJavaScriptEnabled")
    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)

        webView = WebView(this).apply {
            setBackgroundColor(BG_COLOR)
            settings.javaScriptEnabled = true
            settings.domStorageEnabled = true
            // Without a WebChromeClient the WebView silently cancels JS
            // confirm()/prompt() — the console page's delete button relies
            // on confirm().
            webChromeClient = WebChromeClient()
            webViewClient = object : WebViewClient() {
                override fun onReceivedError(
                    view: WebView,
                    request: WebResourceRequest,
                    error: WebResourceError
                ) {
                    if (request.isForMainFrame) showDaemonOffline()
                }
            }
        }
        applySystemBarInsets(webView)
        setContentView(webView)
        webView.loadUrl(CONSOLE_URL)
    }

    override fun onResume() {
        super.onResume()
        if (webView.url == null) webView.loadUrl(CONSOLE_URL)
    }

    @Deprecated("Deprecated in Java")
    override fun onBackPressed() {
        if (webView.canGoBack()) webView.goBack() else super.onBackPressed()
    }

    /**
     * targetSdk 35 enforces edge-to-edge, so the WebView would render under
     * the status/navigation bars; pad it by the system bar insets instead.
     */
    private fun applySystemBarInsets(view: View) {
        view.setOnApplyWindowInsetsListener { v, insets ->
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
                val bars = insets.getInsets(
                    WindowInsets.Type.systemBars() or WindowInsets.Type.displayCutout()
                )
                v.setPadding(bars.left, bars.top, bars.right, bars.bottom)
                WindowInsets.CONSUMED
            } else {
                @Suppress("DEPRECATION")
                v.setPadding(
                    insets.systemWindowInsetLeft,
                    insets.systemWindowInsetTop,
                    insets.systemWindowInsetRight,
                    insets.systemWindowInsetBottom
                )
                @Suppress("DEPRECATION")
                insets.consumeSystemWindowInsets()
            }
        }
    }

    private fun showDaemonOffline() {
        val root = LinearLayout(this).apply {
            orientation = LinearLayout.VERTICAL
            setBackgroundColor(BG_COLOR)
            gravity = Gravity.CENTER
            val pad = (16 * resources.displayMetrics.density).toInt()
            setPadding(pad, pad, pad, pad)
        }

        val title = TextView(this).apply {
            text = "无法连接 ntfy-bridge"
            textSize = 18f
            setTextColor(Color.WHITE)
            gravity = Gravity.CENTER
        }
        val detail = TextView(this).apply {
            text = "daemon 未在 127.0.0.1:9595 运行。\n\n" +
                "请确认：\n" +
                "· ntfy-bridge Magisk/KernelSU 模块已安装并启用\n" +
                "· 设备已完成重启（service.sh 开机自启）\n" +
                "· 模块未被禁用"
            textSize = 14f
            setTextColor(0xFF8B91A0.toInt())
            gravity = Gravity.CENTER
            val pad = (12 * resources.displayMetrics.density).toInt()
            setPadding(0, pad, 0, pad)
        }
        val retry = Button(this).apply {
            text = "重试"
            setOnClickListener {
                setContentView(webView)
                webView.loadUrl(CONSOLE_URL)
            }
        }

        root.addView(title)
        root.addView(detail)
        root.addView(retry)
        applySystemBarInsets(root)
        setContentView(root)
    }
}
