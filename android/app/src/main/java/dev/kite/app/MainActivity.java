package dev.kite.app;

import android.Manifest;
import android.annotation.SuppressLint;
import android.app.Activity;
import android.app.AlertDialog;
import android.app.DownloadManager;
import android.content.ActivityNotFoundException;
import android.content.ContentValues;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.provider.MediaStore;
import android.util.Base64;
import android.view.View;
import android.view.WindowInsetsController;
import android.webkit.CookieManager;
import android.webkit.JavascriptInterface;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.URLUtil;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebStorage;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.ProgressBar;
import android.widget.TextView;
import android.widget.Toast;

import org.json.JSONObject;

import java.io.File;
import java.io.FileOutputStream;
import java.io.OutputStream;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

/**
 * The app: the dashboard of the server in a WebView that fills the screen.
 * The dashboard signs in, starts tasks and answers them exactly as it does
 * in a browser; this class adds what a browser tab does not have on a
 * phone: files in and out, the system's back, colours of the system bars,
 * notifications and text shared from other apps.
 */
public final class MainActivity extends Activity {
    static final String ACTION_CHANGE_SERVER = "dev.kite.app.CHANGE_SERVER";
    private static final int PICK_FILE = 1, ASK_NOTIFY = 2;
    private static final Pattern SESSION_ID = Pattern.compile("[A-Za-z0-9_\\-]{1,80}");
    private static final Pattern RGB = Pattern.compile("rgba?\\((\\d+),\\s*(\\d+),\\s*(\\d+)");

    private String base = "";
    private WebView web;
    private View offline, root;
    private ProgressBar progress;
    private ValueCallback<Uri[]> filePick;
    private boolean failed;
    /** The page in the main frame, as of its last navigation; read from the bridge's thread. */
    private volatile String page = "";
    private String shared;

    // Runs in the page. It tells the app who is signed in and what colour
    // the page has, and hands over the files the page makes in memory.
    private static final String BRIDGE = "(function(){"
            + "if(window.__kiteApp)return;window.__kiteApp=1;"
            + "function sync(){try{KiteAndroid.session(localStorage.getItem('kite_key')||'');"
            + "KiteAndroid.surface(getComputedStyle(document.body).backgroundColor||'');}catch(e){}}"
            + "sync();setInterval(sync,2500);"
            + "var click=HTMLAnchorElement.prototype.click;"
            + "HTMLAnchorElement.prototype.click=function(){if(this.download)window.__kiteName=this.download;return click.apply(this,arguments);};"
            + "document.addEventListener('click',function(e){var a=e.target&&e.target.closest&&e.target.closest('a[download]');if(a)window.__kiteName=a.download;},true);"
            + "})();";

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        base = Prefs.server(this);
        if (base.isEmpty()) {
            startActivity(new Intent(this, SetupActivity.class));
            finish();
            return;
        }
        Uri at = Uri.parse(base);
        if ("http".equals(at.getScheme())) {
            if (!Server.isPrivateHost(at.getHost() == null ? "" : at.getHost().toLowerCase(java.util.Locale.ROOT))) {
                // saved by an older version that allowed http for more names
                toast(getString(R.string.err_http));
                startActivity(new Intent(this, SetupActivity.class));
                finish();
                return;
            }
            toast(getString(R.string.http_warning));
        }
        setContentView(R.layout.main);
        root = findViewById(R.id.root);
        web = findViewById(R.id.web);
        offline = findViewById(R.id.offline);
        progress = findViewById(R.id.progress);
        Insets.pad(root);
        findViewById(R.id.retry).setOnClickListener(v -> load(base + "/#app"));
        findViewById(R.id.change).setOnClickListener(v -> askChangeServer());
        ((TextView) findViewById(R.id.offline_lead)).setText(getString(R.string.offline_lead, base));
        Notifier.channels(this);
        setUpWeb();
        if (state != null && web.restoreState(state) != null) {
            return;
        }
        open(getIntent(), true);
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        if (web != null) open(intent, false);
    }

    /** Acts on what started the app: a notification, shared text, the launcher or its shortcut. */
    private void open(Intent intent, boolean fresh) {
        String action = intent.getAction() == null ? "" : intent.getAction();
        if (ACTION_CHANGE_SERVER.equals(action)) {
            if (fresh) load(base + "/#app");
            askChangeServer();
            return;
        }
        String session = intent.getStringExtra(Notifier.EXTRA_SESSION);
        if (session != null && SESSION_ID.matcher(session).matches()) {
            if (fresh) {
                load(base + "/#app&go=/session/" + session);
            } else {
                web.evaluateJavascript("location.hash='#/session/" + session + "'", null);
            }
            return;
        }
        if (Intent.ACTION_SEND.equals(action)) {
            String text = intent.getStringExtra(Intent.EXTRA_TEXT);
            if (text != null && !text.trim().isEmpty()) {
                shared = text.length() > 20000 ? text.substring(0, 20000) : text;
                if (!fresh) {
                    web.evaluateJavascript("location.hash='#/'", null);
                    fillShared();
                }
            }
        }
        if (fresh) load(base + "/#app");
    }

    private void load(String url) {
        failed = false;
        offline.setVisibility(View.GONE);
        web.loadUrl(url);
    }

    @SuppressLint("SetJavaScriptEnabled")
    private void setUpWeb() {
        WebSettings s = web.getSettings();
        s.setJavaScriptEnabled(true);
        s.setDomStorageEnabled(true);
        s.setDatabaseEnabled(true);
        s.setSupportZoom(false);
        s.setMediaPlaybackRequiresUserGesture(true);
        s.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);
        s.setAllowFileAccess(false);
        s.setAllowContentAccess(false);
        s.setUserAgentString(s.getUserAgentString() + " KiteAndroid/" + BuildConfig.VERSION_NAME);
        CookieManager.getInstance().setAcceptCookie(true);
        web.setBackgroundColor(getColor(R.color.bg));
        web.setOverScrollMode(View.OVER_SCROLL_NEVER);
        web.addJavascriptInterface(new Bridge(), "KiteAndroid");

        web.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                Uri to = request.getUrl();
                if (sameServer(to)) return false;
                // Signing in with an identity provider leaves the server and
                // comes back: that stays in the app. A link a person taps on
                // a page of the server goes to the browser.
                boolean onServer = sameServer(Uri.parse(view.getUrl() == null ? "" : view.getUrl()));
                if (request.isForMainFrame() && "https".equals(to.getScheme()) && (request.isRedirect() || !onServer)) return false;
                openOutside(to);
                return true;
            }

            @Override
            public void onPageStarted(WebView view, String url, android.graphics.Bitmap favicon) {
                page = url == null ? "" : url;
            }

            @Override
            public void doUpdateVisitedHistory(WebView view, String url, boolean reload) {
                page = url == null ? "" : url;
            }

            @Override
            public void onPageFinished(WebView view, String url) {
                if (failed) return;
                offline.setVisibility(View.GONE);
                if (sameServer(Uri.parse(url))) {
                    view.evaluateJavascript(BRIDGE, null);
                    fillShared();
                }
            }

            @Override
            public void onReceivedError(WebView view, WebResourceRequest request, WebResourceError error) {
                if (!request.isForMainFrame()) return;
                failed = true;
                offline.setVisibility(View.VISIBLE);
            }

            @Override
            public boolean onRenderProcessGone(WebView view, RenderProcessGoneDetail detail) {
                // the page's process was killed (usually for memory): start over instead of closing the app
                recreate();
                return true;
            }
        });

        web.setWebChromeClient(new WebChromeClient() {
            @Override
            public void onProgressChanged(WebView view, int p) {
                progress.setProgress(p);
                progress.setVisibility(p < 100 ? View.VISIBLE : View.GONE);
            }

            @Override
            public boolean onShowFileChooser(WebView view, ValueCallback<Uri[]> callback, FileChooserParams params) {
                if (filePick != null) filePick.onReceiveValue(null);
                filePick = callback;
                try {
                    startActivityForResult(params.createIntent(), PICK_FILE);
                } catch (ActivityNotFoundException e) {
                    filePick = null;
                    return false;
                }
                return true;
            }
        });

        web.setDownloadListener((url, userAgent, disposition, mime, length) -> {
            if (url.startsWith("blob:")) {
                // a file the page made in memory: only the page can read it
                web.evaluateJavascript("(function(){var n=window.__kiteName||'';window.__kiteName='';"
                        + "fetch(" + JSONObject.quote(url) + ").then(function(r){return r.blob()}).then(function(b){"
                        + "var f=new FileReader();f.onload=function(){var s=String(f.result);KiteAndroid.save(n,b.type||'',s.slice(s.indexOf(',')+1))};"
                        + "f.onerror=function(){KiteAndroid.saveFailed()};f.readAsDataURL(b)}).catch(function(){KiteAndroid.saveFailed()})})()", null);
                return;
            }
            if (url.startsWith("data:")) {
                int comma = url.indexOf(',');
                String head = comma > 0 ? url.substring(5, comma) : "";
                if (comma > 0 && head.endsWith(";base64")) {
                    saveBytes("", head.substring(0, head.length() - 7).split(";")[0], Base64.decode(url.substring(comma + 1), Base64.DEFAULT));
                } else {
                    toast(getString(R.string.save_failed));
                }
                return;
            }
            Uri from = Uri.parse(url);
            if (!"https".equals(from.getScheme()) && !"http".equals(from.getScheme())) return;
            String name = URLUtil.guessFileName(url, disposition, mime);
            DownloadManager.Request req = new DownloadManager.Request(from)
                    .setTitle(name)
                    .setMimeType(mime)
                    .setNotificationVisibility(DownloadManager.Request.VISIBILITY_VISIBLE_NOTIFY_COMPLETED);
            if (sameServer(from)) {
                // the server knows the app by its sign-in, not by a cookie
                String token = Prefs.token(this);
                if (!token.isEmpty()) req.addRequestHeader("Authorization", "Bearer " + token);
            }
            if (Build.VERSION.SDK_INT >= 29) {
                req.setDestinationInExternalPublicDir(Environment.DIRECTORY_DOWNLOADS, name);
            } else {
                req.setDestinationInExternalFilesDir(this, Environment.DIRECTORY_DOWNLOADS, name);
            }
            getSystemService(DownloadManager.class).enqueue(req);
            toast(getString(R.string.downloading, name));
        });
    }

    /**
     * Opens a link of another site in a Custom Tab when the phone's browser
     * has them: the person sees the real address bar there, and the site gets
     * nothing of the app. The extra is the Custom Tabs protocol itself, so no
     * library is needed for it.
     */
    private void openOutside(Uri to) {
        Intent i = new Intent(Intent.ACTION_VIEW, to);
        if ("https".equals(to.getScheme()) || "http".equals(to.getScheme())) {
            Bundle extras = new Bundle();
            extras.putBinder("android.support.customtabs.extra.SESSION", null);
            i.putExtras(extras);
        }
        try {
            startActivity(i);
        } catch (ActivityNotFoundException e) {
            // nothing on the phone opens that kind of link
        }
    }

    /**
     * The bridge is there for the server's pages only. A page of an identity
     * provider, or any other site the WebView ends up on, must not set the
     * sign-in or save files through it.
     */
    private boolean bridgeAllowed() {
        return sameServer(Uri.parse(page));
    }

    private boolean sameServer(Uri u) {
        Uri b = Uri.parse(base);
        return u.getScheme() != null && u.getScheme().equals(b.getScheme()) && u.getHost() != null && u.getHost().equalsIgnoreCase(b.getHost())
                && port(u) == port(b);
    }

    private static int port(Uri u) {
        return u.getPort() > 0 ? u.getPort() : "http".equals(u.getScheme()) ? 80 : 443;
    }

    /** Puts text shared from another app into the box a new task is typed in, once the page shows it. */
    private void fillShared() {
        if (shared == null) return;
        String text = shared;
        shared = null;
        web.evaluateJavascript("(function(t){var n=0;(function go(){var a=document.querySelector('.prompt textarea');"
                + "if(!a){if(n++<40)setTimeout(go,250);return}"
                + "a.focus();a.value=t;a.dispatchEvent(new Event('input',{bubbles:true}));})()})(" + JSONObject.quote(text) + ")", null);
    }

    private void toast(String text) {
        runOnUiThread(() -> Toast.makeText(this, text, Toast.LENGTH_SHORT).show());
    }

    /** Writes a file the page handed over into the phone's Downloads. */
    private void saveBytes(String name, String mime, byte[] data) {
        if (name == null || name.trim().isEmpty()) name = "kite-download";
        name = name.replaceAll("[\\\\/:*?\"<>|\\p{Cntrl}]", "_");
        if (name.length() > 120) name = name.substring(name.length() - 120);
        try {
            if (Build.VERSION.SDK_INT >= 29) {
                ContentValues v = new ContentValues();
                v.put(MediaStore.Downloads.DISPLAY_NAME, name);
                if (mime != null && !mime.isEmpty()) v.put(MediaStore.Downloads.MIME_TYPE, mime);
                Uri at = getContentResolver().insert(MediaStore.Downloads.EXTERNAL_CONTENT_URI, v);
                if (at == null) throw new java.io.IOException("no place to save");
                try (OutputStream out = getContentResolver().openOutputStream(at)) {
                    out.write(data);
                }
            } else {
                File dir = getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS);
                try (OutputStream out = new FileOutputStream(new File(dir, name))) {
                    out.write(data);
                }
            }
            toast(getString(R.string.saved, name));
        } catch (Exception e) {
            toast(getString(R.string.save_failed));
        }
    }

    /** What the page may call. Each method takes data and nothing else; none of them hands anything back. */
    private final class Bridge {
        @JavascriptInterface
        public void session(String token) {
            if (!bridgeAllowed()) return;
            if (token == null || token.length() > 512) return;
            boolean changed = Prefs.setToken(MainActivity.this, token);
            if (token.isEmpty()) {
                if (changed) PollJob.cancel(MainActivity.this);
                return;
            }
            PollJob.schedule(MainActivity.this);
            if (changed) new Thread(() -> Notifier.check(MainActivity.this), "kite-prime").start();
            runOnUiThread(MainActivity.this::askForNotifications);
        }

        @JavascriptInterface
        public void surface(String css) {
            if (!bridgeAllowed()) return;
            Matcher m = RGB.matcher(css == null ? "" : css);
            if (!m.find()) return;
            int color = Color.rgb(Integer.parseInt(m.group(1)), Integer.parseInt(m.group(2)), Integer.parseInt(m.group(3)));
            runOnUiThread(() -> paintBars(color));
        }

        @JavascriptInterface
        public void save(String name, String mime, String base64) {
            if (!bridgeAllowed()) return;
            if (base64 == null || base64.length() > 64 * 1024 * 1024) {
                toast(getString(R.string.save_failed));
                return;
            }
            try {
                saveBytes(name, mime, Base64.decode(base64, Base64.DEFAULT));
            } catch (IllegalArgumentException e) {
                toast(getString(R.string.save_failed));
            }
        }

        @JavascriptInterface
        public void saveFailed() {
            if (!bridgeAllowed()) return;
            toast(getString(R.string.save_failed));
        }
    }

    private int barColor = 1;

    /** The system bars take the colour of the page, and icons that can be read on it. */
    private void paintBars(int color) {
        if (color == barColor || isFinishing()) return;
        barColor = color;
        boolean light = (Color.red(color) * 299 + Color.green(color) * 587 + Color.blue(color) * 114) / 1000 > 140;
        root.setBackgroundColor(color);
        getWindow().setStatusBarColor(color);
        getWindow().setNavigationBarColor(color);
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController c = getWindow().getInsetsController();
            int both = WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS;
            if (c != null) c.setSystemBarsAppearance(light ? both : 0, both);
        } else {
            View decor = getWindow().getDecorView();
            int flags = decor.getSystemUiVisibility();
            int both = View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR | View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
            decor.setSystemUiVisibility(light ? flags | both : flags & ~both);
        }
    }

    /** Once, when somebody is signed in: without the permission Android 13 shows nothing. */
    private void askForNotifications() {
        if (Build.VERSION.SDK_INT < 33 || Notifier.allowed(this) || Prefs.askedForNotifications(this)) return;
        Prefs.setAskedForNotifications(this);
        requestPermissions(new String[] {Manifest.permission.POST_NOTIFICATIONS}, ASK_NOTIFY);
    }

    private void askChangeServer() {
        new AlertDialog.Builder(this)
                .setTitle(R.string.change_server)
                .setMessage(getString(R.string.change_server_ask, base))
                .setNegativeButton(R.string.cancel, null)
                .setPositiveButton(R.string.disconnect, (d, w) -> {
                    PollJob.cancel(this);
                    Prefs.forget(this);
                    WebStorage.getInstance().deleteAllData();
                    CookieManager.getInstance().removeAllCookies(null);
                    web.clearCache(true);
                    web.clearHistory();
                    startActivity(new Intent(this, SetupActivity.class));
                    finish();
                })
                .show();
    }

    @Override
    protected void onActivityResult(int request, int result, Intent data) {
        super.onActivityResult(request, result, data);
        if (request != PICK_FILE || filePick == null) return;
        filePick.onReceiveValue(WebChromeClient.FileChooserParams.parseResult(result, data));
        filePick = null;
    }

    @Override
    protected void onSaveInstanceState(Bundle out) {
        super.onSaveInstanceState(out);
        if (web != null) web.saveState(out);
    }

    @Override
    protected void onStop() {
        super.onStop();
        // somebody signed in who leaves the app hears about their tasks soon, not in a quarter of an hour
        if (web != null && !Prefs.token(this).isEmpty()) PollJob.soon(this);
    }

    @Override
    public void onBackPressed() {
        if (web != null && offline.getVisibility() != View.VISIBLE && web.canGoBack()) {
            web.goBack();
            return;
        }
        moveTaskToBack(true);
    }

    @Override
    protected void onDestroy() {
        if (web != null) {
            web.removeJavascriptInterface("KiteAndroid");
            web.destroy();
        }
        super.onDestroy();
    }
}
