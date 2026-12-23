package com.xd.xdial.android;

import java.time.LocalDate;

import org.junit.Test;

public final class UpdateReminderTest {
    @Test
    public void respectsSnoozeAndVersionChanges() {
        LocalDate today = LocalDate.of(2026, 12, 31);
        if (UpdateReminder.snoozed("", today)) throw new AssertionError("first launch");
        if (!UpdateReminder.snoozed(today.toString(), today)) throw new AssertionError("same day");
        if (UpdateReminder.snoozed(today.toString(), today.plusDays(1))) throw new AssertionError("next day");

        String date = today.toString();
        if (UpdateReminder.shouldNotify(42, 0, 42, date, "", today)) throw new AssertionError("already offered today");
        if (UpdateReminder.shouldNotify(43, 0, 42, date, date, today)) throw new AssertionError("snoozed today");
        if (!UpdateReminder.shouldNotify(42, 0, 42, date, date, today.plusDays(1))) throw new AssertionError("retry after later");
        if (!UpdateReminder.shouldNotify(42, 0, 42, "", "", today)) throw new AssertionError("legacy shown flag");
        if (UpdateReminder.shouldNotify(42, 42, 0, "", "", today)) throw new AssertionError("duplicate notification");
        if (!UpdateReminder.shouldNotify(43, 42, 42, date, "", today)) throw new AssertionError("newer release");
    }
}
