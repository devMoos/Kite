package dev.kite.app;

import android.Manifest;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.os.Build;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.Arrays;
import java.util.HashSet;
import java.util.Set;

/**
 * Notifications of the server as notifications of the phone. There is no
 * push service behind this: the app asks the server itself, from a job
 * Android runs about every quarter of an hour while the app is closed.
 */
final class Notifier {
    static final String EXTRA_SESSION = "session";
    private static final String APPROVALS = "approvals", TASKS = "tasks";
    private static final Set<String> SHOWN = new HashSet<>(Arrays.asList("approval", "done", "failed", "violation", "deferred"));

    private Notifier() {}

    static void channels(Context c) {
        NotificationManager nm = c.getSystemService(NotificationManager.class);
        NotificationChannel a = new NotificationChannel(APPROVALS, c.getString(R.string.channel_approvals), NotificationManager.IMPORTANCE_HIGH);
        a.setDescription(c.getString(R.string.channel_approvals_about));
        NotificationChannel t = new NotificationChannel(TASKS, c.getString(R.string.channel_tasks), NotificationManager.IMPORTANCE_DEFAULT);
        t.setDescription(c.getString(R.string.channel_tasks_about));
        nm.createNotificationChannel(a);
        nm.createNotificationChannel(t);
    }

    static boolean allowed(Context c) {
        return Build.VERSION.SDK_INT < 33 || c.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) == PackageManager.PERMISSION_GRANTED;
    }

    /**
     * Asks the server for notifications and shows the new ones. What was
     * there when the account signed in is skipped: only what happens from
     * then on is news. Runs off the main thread.
     */
    static void check(Context c) {
        String base = Prefs.server(c), token = Prefs.token(c);
        if (base.isEmpty() || token.isEmpty()) return;
        try {
            Server.Answer a = Server.get(base, "/notifications?limit=30", token);
            if (a.status == 401) {
                // the sign-in has ended; the page asks for a new one when it is opened
                Prefs.setToken(c, "");
                return;
            }
            if (a.status != 200) return;
            JSONArray items = new JSONObject(a.body).optJSONArray("items");
            if (items == null) return;
            Set<String> seen = Prefs.seen(c);
            boolean primed = Prefs.primed(c), may = allowed(c);
            // the list comes newest first; show in the order things happened
            for (int i = items.length() - 1; i >= 0; i--) {
                JSONObject n = items.getJSONObject(i);
                String id = n.optString("id");
                if (id.isEmpty() || !seen.add(id)) continue;
                if (primed && may && !n.optBoolean("read") && SHOWN.contains(n.optString("kind"))) show(c, n);
            }
            Prefs.setSeen(c, seen);
        } catch (Exception e) {
            // no network or a server that is down: the next run tries again
        }
    }

    private static void show(Context c, JSONObject n) {
        channels(c);
        String id = n.optString("id"), kind = n.optString("kind"), session = n.optString("session_id");
        Intent open = new Intent(c, MainActivity.class).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK | Intent.FLAG_ACTIVITY_SINGLE_TOP);
        if (!session.isEmpty()) open.putExtra(EXTRA_SESSION, session);
        // a different request code per notification, or they would all open the same task
        PendingIntent pi = PendingIntent.getActivity(c, id.hashCode(), open, PendingIntent.FLAG_UPDATE_CURRENT | PendingIntent.FLAG_IMMUTABLE);
        String body = n.optString("body");
        Notification.Builder b = new Notification.Builder(c, kind.equals("approval") ? APPROVALS : TASKS)
                .setSmallIcon(R.drawable.ic_stat_kite)
                .setColor(c.getColor(R.color.blue))
                .setContentTitle(n.optString("title", c.getString(R.string.app_name)))
                .setContentIntent(pi)
                .setAutoCancel(true)
                .setCategory(kind.equals("approval") ? Notification.CATEGORY_MESSAGE : Notification.CATEGORY_STATUS);
        if (!body.isEmpty()) b.setContentText(body).setStyle(new Notification.BigTextStyle().bigText(body));
        // a locked screen shows that something happened, not what: task titles can be private
        Notification hidden = new Notification.Builder(c, kind.equals("approval") ? APPROVALS : TASKS)
                .setSmallIcon(R.drawable.ic_stat_kite)
                .setColor(c.getColor(R.color.blue))
                .setContentTitle(c.getString(R.string.app_name))
                .setContentText(c.getString(R.string.notify_public))
                .build();
        b.setVisibility(Notification.VISIBILITY_PRIVATE).setPublicVersion(hidden);
        c.getSystemService(NotificationManager.class).notify(id.hashCode(), b.build());
    }
}
