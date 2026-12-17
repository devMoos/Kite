package dev.kite.app;

import android.app.Activity;
import android.content.Intent;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.view.View;
import android.view.inputmethod.EditorInfo;
import android.widget.Button;
import android.widget.EditText;
import android.widget.TextView;

import org.json.JSONObject;

/** The first screen: which Kite server this app is the window of. */
public final class SetupActivity extends Activity {
    private EditText address;
    private TextView error;
    private Button connect;
    private final Handler main = new Handler(Looper.getMainLooper());

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        setContentView(R.layout.setup);
        Insets.pad(findViewById(R.id.root));
        address = findViewById(R.id.address);
        error = findViewById(R.id.error);
        connect = findViewById(R.id.connect);
        connect.setOnClickListener(v -> check());
        address.setOnEditorActionListener((v, action, event) -> {
            if (action == EditorInfo.IME_ACTION_GO || action == EditorInfo.IME_ACTION_DONE || action == EditorInfo.IME_NULL) {
                check();
                return true;
            }
            return false;
        });
        address.requestFocus();
    }

    private void fail(int message) {
        error.setText(message);
        error.setVisibility(View.VISIBLE);
        connect.setEnabled(true);
        connect.setText(R.string.setup_connect);
    }

    /** Asks the address whether it is a Kite server, and keeps it when it is. */
    private void check() {
        final String base;
        try {
            base = Server.normalize(address.getText().toString());
        } catch (Server.BadAddress e) {
            fail(e.message);
            return;
        }
        error.setVisibility(View.GONE);
        connect.setEnabled(false);
        connect.setText(R.string.setup_checking);
        new Thread(() -> {
            int problem = 0;
            try {
                Server.Answer a = Server.get(base, "/api/health", null);
                if (a.status != 200 || !new JSONObject(a.body).optBoolean("ok")) problem = R.string.err_not_kite;
            } catch (org.json.JSONException e) {
                problem = R.string.err_not_kite;
            } catch (Exception e) {
                problem = R.string.err_unreachable;
            }
            final int p = problem;
            main.post(() -> {
                if (isFinishing() || isDestroyed()) return;
                if (p != 0) {
                    fail(p);
                    return;
                }
                Prefs.setServer(this, base);
                startActivity(new Intent(this, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_CLEAR_TOP));
                finish();
            });
        }, "kite-setup").start();
    }
}
