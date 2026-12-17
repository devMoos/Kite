package dev.kite.app;

import android.app.job.JobInfo;
import android.app.job.JobParameters;
import android.app.job.JobScheduler;
import android.app.job.JobService;
import android.content.ComponentName;
import android.content.Context;

/** The job that looks for notifications while the app is not open. */
public final class PollJob extends JobService {
    private static final int EVERY = 1, SOON = 2;

    /** Every quarter of an hour, the shortest period Android allows, also after a restart of the phone. */
    static void schedule(Context c) {
        JobScheduler js = c.getSystemService(JobScheduler.class);
        if (js.getPendingJob(EVERY) != null) return;
        js.schedule(new JobInfo.Builder(EVERY, new ComponentName(c, PollJob.class))
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                .setPeriodic(15 * 60 * 1000L)
                .setPersisted(true)
                .build());
    }

    /** Once more a minute after the app was left: that is when a task just started tends to ask. */
    static void soon(Context c) {
        c.getSystemService(JobScheduler.class).schedule(new JobInfo.Builder(SOON, new ComponentName(c, PollJob.class))
                .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
                .setMinimumLatency(60 * 1000L)
                .setOverrideDeadline(4 * 60 * 1000L)
                .build());
    }

    static void cancel(Context c) {
        c.getSystemService(JobScheduler.class).cancelAll();
    }

    @Override
    public boolean onStartJob(JobParameters params) {
        new Thread(() -> {
            Notifier.check(getApplicationContext());
            jobFinished(params, false);
        }, "kite-poll").start();
        return true;
    }

    @Override
    public boolean onStopJob(JobParameters params) {
        return false;
    }
}
