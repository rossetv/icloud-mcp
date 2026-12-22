#import <EventKit/EventKit.h>
#import <Foundation/Foundation.h>
#include "bridge.h"

static const NSTimeInterval kFetchTimeout = 30;
static const NSUInteger kMaxReminders = 2000;

// EventKit can add attendees, but its public headers leave these out. Check each with
// respondsToSelector: before calling it, since a macOS update may remove it.
@interface NSObject (EventKitAttendees)
+ (id)attendeeWithName:(NSString *)name emailAddress:(NSString *)email;
- (void)addAttendee:(id)attendee;
- (BOOL)allowsAttendeesModifications;
- (NSString *)emailAddress;
@end

static EKEventStore *store(void) {
	static EKEventStore *s;
	static dispatch_once_t once;
	dispatch_once(&once, ^{ s = [EKEventStore new]; });
	return s;
}

static void fail(NSString *msg) {
	@throw [NSException exceptionWithName:@"bridge" reason:msg userInfo:nil];
}

static NSString *str(id v) { return [v isKindOfClass:NSString.class] ? v : nil; }

// Times cross the bridge as RFC 3339 instants, or as YYYY-MM-DD for all-day.
// Calls are serialised, and the formatters are made once; the date-only one
// follows the system zone as it changes.
static NSDateFormatter *dayFormatter(void) {
	static NSDateFormatter *f;
	static dispatch_once_t once;
	dispatch_once(&once, ^{
		f = [NSDateFormatter new];
		f.locale = [NSLocale localeWithLocaleIdentifier:@"en_US_POSIX"];
		f.timeZone = NSTimeZone.localTimeZone;
		f.dateFormat = @"yyyy-MM-dd";
	});
	return f;
}

static NSISO8601DateFormatter *instantFormatter(void) {
	static NSISO8601DateFormatter *f;
	static dispatch_once_t once;
	dispatch_once(&once, ^{ f = [NSISO8601DateFormatter new]; });
	return f;
}

static NSDate *parseTime(NSString *s) {
	if (s.length == 0) return nil;
	if (s.length == 10) return [dayFormatter() dateFromString:s];
	return [instantFormatter() dateFromString:s];
}

static NSString *fmtTime(NSDate *d, BOOL dateOnly) {
	if (!d) return @"";
	return dateOnly ? [dayFormatter() stringFromDate:d] : [instantFormatter() stringFromDate:d];
}

static NSString *hexColor(EKCalendar *c) {
	CGColorRef col = c.CGColor;
	if (!col || CGColorGetNumberOfComponents(col) < 3) return @"";
	const CGFloat *p = CGColorGetComponents(col);
	return [NSString stringWithFormat:@"#%02X%02X%02X", (int)lround(p[0] * 255), (int)lround(p[1] * 255), (int)lround(p[2] * 255)];
}

static NSString *calType(EKCalendarType t) {
	switch (t) {
	case EKCalendarTypeLocal: return @"local";
	case EKCalendarTypeCalDAV: return @"caldav";
	case EKCalendarTypeExchange: return @"exchange";
	case EKCalendarTypeSubscription: return @"subscription";
	case EKCalendarTypeBirthday: return @"birthday";
	}
	return @"other";
}

static NSDictionary *calDict(EKCalendar *c) {
	return @{@"id": c.calendarIdentifier ?: @"", @"title": c.title ?: @"", @"source": c.source.title ?: @"",
		@"colour": hexColor(c), @"writable": @(c.allowsContentModifications), @"type": calType(c.type)};
}

static NSArray *calendarsFor(id ids) {
	if (![ids isKindOfClass:NSArray.class] || [ids count] == 0) return nil;
	NSMutableArray *out = [NSMutableArray new];
	for (id i in ids) {
		EKCalendar *c = str(i) ? [store() calendarWithIdentifier:i] : nil;
		if (!c) fail(@"unknown calendar");
		[out addObject:c];
	}
	return out;
}

static NSString *partRole(EKParticipantRole r) {
	switch (r) {
	case EKParticipantRoleRequired: return @"required";
	case EKParticipantRoleOptional: return @"optional";
	case EKParticipantRoleChair: return @"chair";
	case EKParticipantRoleNonParticipant: return @"non-participant";
	default: return @"unknown";
	}
}

static NSString *partStatus(EKParticipantStatus s) {
	switch (s) {
	case EKParticipantStatusPending: return @"pending";
	case EKParticipantStatusAccepted: return @"accepted";
	case EKParticipantStatusDeclined: return @"declined";
	case EKParticipantStatusTentative: return @"tentative";
	case EKParticipantStatusDelegated: return @"delegated";
	case EKParticipantStatusCompleted: return @"completed";
	case EKParticipantStatusInProcess: return @"in-process";
	default: return @"unknown";
	}
}

// partEmail is a participant's address; their URL is not always a mailto one.
static NSString *partEmail(EKParticipant *p) {
	NSString *email = [p respondsToSelector:@selector(emailAddress)] ? str([(id)p emailAddress]) : nil;
	if (email.length) return email;
	NSString *url = p.URL.absoluteString ?: @"";
	return [url.lowercaseString hasPrefix:@"mailto:"] ? [url substringFromIndex:7] : @"";
}

static NSDictionary *partDict(EKParticipant *p) {
	return @{@"name": p.name ?: @"", @"email": partEmail(p), @"role": partRole(p.participantRole), @"status": partStatus(p.participantStatus)};
}

static NSString *availName(EKEventAvailability a) {
	switch (a) {
	case EKEventAvailabilityBusy: return @"busy";
	case EKEventAvailabilityFree: return @"free";
	case EKEventAvailabilityTentative: return @"tentative";
	case EKEventAvailabilityUnavailable: return @"unavailable";
	default: return @"";
	}
}

static NSString *freqName(EKRecurrenceFrequency f) {
	switch (f) {
	case EKRecurrenceFrequencyDaily: return @"daily";
	case EKRecurrenceFrequencyWeekly: return @"weekly";
	case EKRecurrenceFrequencyMonthly: return @"monthly";
	case EKRecurrenceFrequencyYearly: return @"yearly";
	}
	return @"";
}

static NSDictionary *eventDict(EKEvent *e) {
	BOOL ad = e.allDay;
	NSMutableDictionary *d = [@{@"id": e.eventIdentifier ?: @"", @"calendarId": e.calendar.calendarIdentifier ?: @"",
		@"calendarTitle": e.calendar.title ?: @"", @"title": e.title ?: @"",
		@"start": fmtTime(e.startDate, ad), @"end": fmtTime(e.endDate, ad), @"allDay": @(ad),
		@"location": e.location ?: @"", @"notes": e.notes ?: @"", @"url": e.URL.absoluteString ?: @"",
		@"timeZone": e.timeZone.name ?: @"", @"availability": availName(e.availability)} mutableCopy];
	EKRecurrenceRule *rule = e.recurrenceRules.firstObject;
	if (rule) {
		NSMutableDictionary *r = [@{@"frequency": freqName(rule.frequency), @"interval": @(rule.interval)} mutableCopy];
		if (rule.recurrenceEnd.occurrenceCount > 0) r[@"count"] = @(rule.recurrenceEnd.occurrenceCount);
		if (rule.recurrenceEnd.endDate) r[@"until"] = fmtTime(rule.recurrenceEnd.endDate, NO);
		d[@"recurrence"] = r;
	}
	NSMutableArray *att = [NSMutableArray new];
	for (EKParticipant *p in e.attendees) [att addObject:partDict(p)];
	d[@"attendees"] = att;
	if (e.organizer) d[@"organiser"] = partDict(e.organizer);
	return d;
}

static EKEvent *findEvent(NSString *eid, NSString *occurrence) {
	if (!eid) fail(@"event id is required");
	NSDate *occ = parseTime(occurrence);
	EKEvent *found = nil;
	if (!occ) {
		found = [store() eventWithIdentifier:eid];
	} else {
		NSDate *from = [occ dateByAddingTimeInterval:-86400], *to = [occ dateByAddingTimeInterval:2 * 86400];
		NSPredicate *p = [store() predicateForEventsWithStartDate:from endDate:to calendars:nil];
		for (EKEvent *e in [store() eventsMatchingPredicate:p]) {
			if ([e.eventIdentifier isEqualToString:eid] && fabs([e.startDate timeIntervalSinceDate:occ]) < 1) { found = e; break; }
		}
	}
	if (!found) fail(@"event not found");
	return found;
}

static NSDate *endOfDay(NSDate *d) {
	NSDate *next = [[NSCalendar currentCalendar] dateByAddingUnit:NSCalendarUnitDay value:1 toDate:d options:0];
	return [next dateByAddingTimeInterval:-1];
}

// parseURL maps an empty string to nil, which clears the URL, and refuses text that is not a URL.
static NSURL *parseURL(NSString *s) {
	if (s.length == 0) return nil;
	NSURL *u = [NSURL URLWithString:s];
	if (!u) fail(@"bad url");
	return u;
}

static void applyEvent(EKEvent *e, NSDictionary *a) {
	if (a[@"allDay"]) e.allDay = [a[@"allDay"] boolValue];
	if (str(a[@"title"])) e.title = a[@"title"];
	if (str(a[@"location"])) e.location = a[@"location"];
	if (str(a[@"notes"])) e.notes = a[@"notes"];
	if (str(a[@"url"])) e.URL = parseURL(a[@"url"]);
	if (str(a[@"timeZone"])) {
		NSTimeZone *tz = [a[@"timeZone"] length] ? [NSTimeZone timeZoneWithName:a[@"timeZone"]] : nil;
		if ([a[@"timeZone"] length] && !tz) fail(@"unknown time zone");
		e.timeZone = tz;
	}
	if (str(a[@"start"])) {
		NSDate *d = parseTime(a[@"start"]);
		if (!d) fail(@"bad start time");
		NSDate *oldStart = e.startDate, *oldEnd = e.endDate;
		e.startDate = d;
		// Moving the start alone moves the whole event; an all-day one keeps its length in calendar days and ends at the end of its last day, so a daylight-saving change does not shift its end.
		if (!str(a[@"end"]) && oldStart && oldEnd) {
			NSCalendar *cal = [NSCalendar currentCalendar];
			if (e.allDay) {
				NSInteger days = [cal components:NSCalendarUnitDay fromDate:oldStart toDate:oldEnd options:0].day;
				NSDate *day = [cal startOfDayForDate:d];
				e.startDate = day;
				e.endDate = endOfDay([cal dateByAddingUnit:NSCalendarUnitDay value:days toDate:day options:0]);
			} else {
				e.endDate = [d dateByAddingTimeInterval:[oldEnd timeIntervalSinceDate:oldStart]];
			}
		}
	}
	if (str(a[@"end"])) {
		NSDate *d = parseTime(a[@"end"]);
		if (!d) fail(@"bad end time");
		e.endDate = ([a[@"end"] length] == 10 && e.allDay) ? endOfDay(d) : d;
	}
	if ([a[@"alarms"] isKindOfClass:NSArray.class]) {
		for (EKAlarm *old in [e.alarms copy]) [e removeAlarm:old];
		for (NSNumber *m in a[@"alarms"]) [e addAlarm:[EKAlarm alarmWithRelativeOffset:-60.0 * m.doubleValue]];
	}
	NSDictionary *rec = a[@"recurrence"];
	if ([rec isKindOfClass:NSDictionary.class]) {
		EKRecurrenceFrequency f = EKRecurrenceFrequencyDaily;
		NSString *fn = str(rec[@"frequency"]);
		if ([fn isEqualToString:@"weekly"]) f = EKRecurrenceFrequencyWeekly;
		else if ([fn isEqualToString:@"monthly"]) f = EKRecurrenceFrequencyMonthly;
		else if ([fn isEqualToString:@"yearly"]) f = EKRecurrenceFrequencyYearly;
		NSInteger count = [rec[@"count"] integerValue], interval = [rec[@"interval"] integerValue];
		// The bounds must match maxCount and maxInterval in events.go.
		if (count < 0 || count > 1000 || interval < 0 || interval > 999) fail(@"bad recurrence");
		EKRecurrenceEnd *end = nil;
		if (count > 0) end = [EKRecurrenceEnd recurrenceEndWithOccurrenceCount:(NSUInteger)count];
		else if (str(rec[@"until"])) {
			NSDate *u = parseTime(rec[@"until"]);
			if (!u) fail(@"bad recurrence end");
			end = [EKRecurrenceEnd recurrenceEndWithEndDate:u];
		}
		for (EKRecurrenceRule *old in [e.recurrenceRules copy]) [e removeRecurrenceRule:old];
		[e addRecurrenceRule:[[EKRecurrenceRule alloc] initRecurrenceWithFrequency:f interval:MAX(1, interval) end:end]];
	}
}

static void checkWritable(EKCalendar *c) {
	if (!c || !c.allowsContentModifications) fail(@"calendar is read-only");
}

static EKSpan spanOf(NSDictionary *a) {
	return [str(a[@"span"]) isEqualToString:@"future"] ? EKSpanFutureEvents : EKSpanThisEvent;
}

// saveFailure says why EventKit refused, in fixed words that hold no content.
static NSString *saveFailure(NSError *err, NSString *fallback) {
	if ([err.domain isEqualToString:EKErrorDomain]) {
		switch (err.code) {
		case EKErrorCalendarReadOnly: return @"calendar is read-only";
		case EKErrorDatesInverted: return @"the end is before the start";
		case EKErrorNoStartDate: return @"the event has no start";
		case EKErrorNoEndDate: return @"the event has no end";
		case EKErrorNoCalendar: return @"the event has no calendar";
		case EKErrorStartDateTooFarInFuture: return @"the start is too far ahead";
		case EKErrorDurationGreaterThanRecurrence: return @"the event is longer than its repeat";
		case EKErrorAlarmGreaterThanRecurrence: return @"the alarm is later than its repeat";
		}
	}
	return fallback;
}

static void save(EKEvent *e, EKSpan span) {
	NSError *err = nil;
	if (![store() saveEvent:e span:span commit:YES error:&err]) fail(saveFailure(err, @"could not save the event"));
}

// changeAndSave undoes the change when any of it fails: the store lives on, and a later save of the event would keep it.
static void changeAndSave(EKEvent *e, EKSpan span, void (^change)(void)) {
	@try {
		change();
		save(e, span);
	} @catch (NSException *ex) {
		[e rollback];
		@throw;
	}
}

// A repeating event changed or deleted "this only" needs the occurrence, or the first one is hit.
static void needOccurrence(EKEvent *e, NSDictionary *a) {
	if (e.hasRecurrenceRules && spanOf(a) == EKSpanThisEvent && parseTime(str(a[@"occurrence"])) == nil)
		fail(@"this event repeats; say which occurrence");
}

static BOOL isInvited(EKEvent *e, NSString *email) {
	for (EKParticipant *p in e.attendees)
		if ([partEmail(p) caseInsensitiveCompare:email] == NSOrderedSame) return YES;
	return NO;
}

// addAttendees returns how many people it added; the rest were already invited.
static NSUInteger addAttendees(EKEvent *e, NSArray *people) {
	Class cls = NSClassFromString(@"EKAttendee");
	if (![cls respondsToSelector:@selector(attendeeWithName:emailAddress:)] || ![e respondsToSelector:@selector(addAttendee:)] ||
		![e respondsToSelector:@selector(allowsAttendeesModifications)])
		fail(@"this version of macOS does not let the program add attendees");
	if (e.organizer && !e.organizer.isCurrentUser) fail(@"someone else organises this event, so only they can invite people");
	if (e.calendar.type == EKCalendarTypeLocal || ![e allowsAttendeesModifications]) fail(@"this event does not take new attendees");
	NSUInteger added = 0;
	for (NSDictionary *p in people) {
		NSString *email = str(p[@"email"]), *name = str(p[@"name"]);
		if (email.length == 0) fail(@"an attendee has no email");
		if (isInvited(e, email)) continue;
		id attendee = [cls attendeeWithName:name.length ? name : nil emailAddress:email];
		if (!attendee) fail(@"could not add the attendee");
		[e addAttendee:attendee];
		added++;
	}
	if (added == 0) fail(e.hasRecurrenceRules || e.isDetached ? @"everyone given is already invited to this occurrence; for later ones, start from the next occurrence" : @"everyone given is already invited");
	return added;
}

static BOOL containsText(NSString *text, NSString *a, NSString *b, NSString *c) {
	if (text.length == 0) return YES;
	for (NSString *f in @[a ?: @"", b ?: @"", c ?: @""])
		if ([f rangeOfString:text options:NSCaseInsensitiveSearch].location != NSNotFound) return YES;
	return NO;
}

static NSDate *dueDate(EKReminder *r) {
	NSDateComponents *c = r.dueDateComponents;
	if (!c) return nil;
	return [(c.calendar ?: [NSCalendar currentCalendar]) dateFromComponents:c];
}

static NSDictionary *reminderDict(EKReminder *r) {
	NSDateComponents *c = r.dueDateComponents;
	NSString *due = @"";
	BOOL dueAllDay = NO;
	if (c) {
		if (c.hour == NSDateComponentUndefined) {
			dueAllDay = YES;
			due = [NSString stringWithFormat:@"%04ld-%02ld-%02ld", (long)c.year, (long)c.month, (long)c.day];
		} else {
			NSCalendar *cal = c.calendar ?: [NSCalendar currentCalendar];
			due = fmtTime([cal dateFromComponents:c], NO);
		}
	}
	return @{@"id": r.calendarItemIdentifier ?: @"", @"listId": r.calendar.calendarIdentifier ?: @"",
		@"listTitle": r.calendar.title ?: @"", @"title": r.title ?: @"", @"notes": r.notes ?: @"",
		@"due": due, @"dueAllDay": @(dueAllDay), @"priority": @(r.priority), @"completed": @(r.completed),
		@"completionDate": fmtTime(r.completionDate, NO), @"url": r.URL.absoluteString ?: @""};
}

static EKReminder *findReminder(NSString *rid) {
	EKCalendarItem *i = rid ? [store() calendarItemWithIdentifier:rid] : nil;
	if (![i isKindOfClass:EKReminder.class]) fail(@"reminder not found");
	return (EKReminder *)i;
}

static void applyReminder(EKReminder *r, NSDictionary *a) {
	if (str(a[@"title"])) r.title = a[@"title"];
	if (str(a[@"notes"])) r.notes = a[@"notes"];
	if (str(a[@"url"])) r.URL = parseURL(a[@"url"]);
	if (a[@"priority"]) r.priority = [a[@"priority"] unsignedIntegerValue];
	if (str(a[@"due"])) {
		NSString *s = a[@"due"];
		if (s.length == 0) {
			r.dueDateComponents = nil;
		} else {
			NSDate *d = parseTime(s);
			if (!d) fail(@"bad due time");
			NSCalendarUnit u = NSCalendarUnitYear | NSCalendarUnitMonth | NSCalendarUnitDay;
			if (s.length != 10) u |= NSCalendarUnitHour | NSCalendarUnitMinute | NSCalendarUnitSecond;
			r.dueDateComponents = [[NSCalendar currentCalendar] components:u fromDate:d];
		}
	}
}

static void saveReminder(EKReminder *r) {
	NSError *err = nil;
	if (![store() saveReminder:r commit:YES error:&err]) fail(@"could not save the reminder");
}

static BOOL requestAccess(BOOL events) {
	dispatch_semaphore_t sem = dispatch_semaphore_create(0);
	__block BOOL ok = NO;
	void (^done)(BOOL, NSError *) = ^(BOOL granted, NSError *e) { ok = granted; dispatch_semaphore_signal(sem); };
	if (events) [store() requestFullAccessToEventsWithCompletion:done];
	else [store() requestFullAccessToRemindersWithCompletion:done];
	dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
	return ok;
}

static id run(NSString *op, NSDictionary *a) {
	if ([op isEqualToString:@"status"]) {
		return @{@"events": @([EKEventStore authorizationStatusForEntityType:EKEntityTypeEvent]),
			@"reminders": @([EKEventStore authorizationStatusForEntityType:EKEntityTypeReminder])};
	}
	if ([op isEqualToString:@"requestAccess"]) {
		BOOL ev = requestAccess(YES), rem = requestAccess(NO);
		return @{@"events": @(ev), @"reminders": @(rem)};
	}
	if ([op isEqualToString:@"calendars"] || [op isEqualToString:@"reminderLists"]) {
		EKEntityType t = [op isEqualToString:@"calendars"] ? EKEntityTypeEvent : EKEntityTypeReminder;
		NSMutableArray *out = [NSMutableArray new];
		for (EKCalendar *c in [store() calendarsForEntityType:t]) [out addObject:calDict(c)];
		return out;
	}
	if ([op isEqualToString:@"events"]) {
		NSDate *from = parseTime(str(a[@"from"])), *to = parseTime(str(a[@"to"]));
		if (!from || !to) fail(@"bad time range");
		NSPredicate *p = [store() predicateForEventsWithStartDate:from endDate:to calendars:calendarsFor(a[@"calendarIds"])];
		NSString *text = str(a[@"text"]);
		NSMutableArray *hits = [NSMutableArray new];
		for (EKEvent *e in [store() eventsMatchingPredicate:p]) {
			if (text && !containsText(text, e.title, e.location, e.notes)) continue;
			[hits addObject:e];
		}
		[hits sortWithOptions:NSSortStable usingComparator:^NSComparisonResult(EKEvent *x, EKEvent *y) {
			return [x.startDate compare:y.startDate];
		}];
		NSUInteger cap = [a[@"limit"] isKindOfClass:NSNumber.class] ? [a[@"limit"] unsignedIntegerValue] : NSUIntegerMax;
		NSMutableArray *out = [NSMutableArray new];
		for (EKEvent *e in hits) {
			if (out.count >= cap) break;
			[out addObject:eventDict(e)];
		}
		return out;
	}
	if ([op isEqualToString:@"event"]) return eventDict(findEvent(str(a[@"id"]), str(a[@"occurrence"])));
	if ([op isEqualToString:@"createEvent"]) {
		EKEvent *e = [EKEvent eventWithEventStore:store()];
		EKCalendar *c = str(a[@"calendarId"]) ? [store() calendarWithIdentifier:a[@"calendarId"]] : store().defaultCalendarForNewEvents;
		if (!c && str(a[@"calendarId"])) fail(@"unknown calendar");
		checkWritable(c);
		e.calendar = c;
		applyEvent(e, a);
		save(e, EKSpanThisEvent);
		return eventDict(e);
	}
	if ([op isEqualToString:@"updateEvent"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		changeAndSave(e, spanOf(a), ^{
			if (str(a[@"calendarId"])) {
				EKCalendar *c = [store() calendarWithIdentifier:a[@"calendarId"]];
				if (!c) fail(@"unknown calendar");
				checkWritable(c);
				e.calendar = c;
			}
			applyEvent(e, a);
		});
		return eventDict(e);
	}
	if ([op isEqualToString:@"addAttendees"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		__block NSUInteger added = 0;
		changeAndSave(e, spanOf(a), ^{ added = addAttendees(e, [a[@"attendees"] isKindOfClass:NSArray.class] ? a[@"attendees"] : @[]); });
		return @{@"event": eventDict(e), @"added": @(added)};
	}
	if ([op isEqualToString:@"deleteEvent"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		NSDictionary *d = eventDict(e);
		NSError *err = nil;
		if (![store() removeEvent:e span:spanOf(a) commit:YES error:&err]) fail(saveFailure(err, @"could not delete the event"));
		return d;
	}
	if ([op isEqualToString:@"reminders"]) {
		NSArray *lists = calendarsFor(a[@"listIds"]);
		NSPredicate *p;
		if (![a[@"completed"] isKindOfClass:NSNumber.class]) p = [store() predicateForRemindersInCalendars:lists];
		else if ([a[@"completed"] boolValue]) p = [store() predicateForCompletedRemindersWithCompletionDateStarting:nil ending:nil calendars:lists];
		else p = [store() predicateForIncompleteRemindersWithDueDateStarting:parseTime(str(a[@"dueFrom"])) ending:parseTime(str(a[@"dueTo"])) calendars:lists];
		dispatch_semaphore_t sem = dispatch_semaphore_create(0);
		__block NSArray *found = nil;
		[store() fetchRemindersMatchingPredicate:p completion:^(NSArray *rs) { found = rs; dispatch_semaphore_signal(sem); }];
		if (dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(kFetchTimeout * NSEC_PER_SEC))) != 0) fail(@"reminders took too long");
		NSString *text = str(a[@"text"]);
		NSDate *dueFrom = parseTime(str(a[@"dueFrom"])), *dueTo = parseTime(str(a[@"dueTo"]));
		NSMutableArray *hits = [NSMutableArray new];
		BOOL truncated = NO;
		for (EKReminder *r in found) {
			if (text && !containsText(text, r.title, r.notes, nil)) continue;
			if (dueFrom || dueTo) {
				NSDate *d = dueDate(r);
				if (!d || (dueFrom && [d compare:dueFrom] == NSOrderedAscending) || (dueTo && [d compare:dueTo] == NSOrderedDescending)) continue;
			}
			if (hits.count >= kMaxReminders) { truncated = YES; break; }
			[hits addObject:r];
		}
		[hits sortWithOptions:NSSortStable usingComparator:^NSComparisonResult(EKReminder *x, EKReminder *y) {
			NSDate *dx = dueDate(x), *dy = dueDate(y);
			if (!dx || !dy) return dx ? NSOrderedAscending : (dy ? NSOrderedDescending : NSOrderedSame);
			return [dx compare:dy];
		}];
		NSUInteger cap = [a[@"limit"] isKindOfClass:NSNumber.class] ? [a[@"limit"] unsignedIntegerValue] : NSUIntegerMax;
		NSMutableArray *out = [NSMutableArray new];
		for (EKReminder *r in hits) {
			if (out.count >= cap) break;
			[out addObject:reminderDict(r)];
		}
		return @{@"reminders": out, @"truncated": @(truncated)};
	}
	if ([op isEqualToString:@"createReminder"]) {
		EKReminder *r = [EKReminder reminderWithEventStore:store()];
		EKCalendar *c = str(a[@"listId"]) ? [store() calendarWithIdentifier:a[@"listId"]] : store().defaultCalendarForNewReminders;
		if (!c && str(a[@"listId"])) fail(@"unknown calendar");
		checkWritable(c);
		r.calendar = c;
		applyReminder(r, a);
		saveReminder(r);
		return reminderDict(r);
	}
	if ([op isEqualToString:@"updateReminder"]) {
		EKReminder *r = findReminder(str(a[@"id"]));
		@try {
			applyReminder(r, a);
			if (a[@"completed"]) r.completed = [a[@"completed"] boolValue];
			saveReminder(r);
		} @catch (NSException *ex) {
			[r rollback];
			@throw;
		}
		return reminderDict(r);
	}
	if ([op isEqualToString:@"deleteReminder"]) {
		EKReminder *r = findReminder(str(a[@"id"]));
		NSDictionary *d = reminderDict(r);
		NSError *err = nil;
		if (![store() removeReminder:r commit:YES error:&err]) fail(@"could not delete the reminder");
		return d;
	}
	fail(@"unknown operation");
	return nil;
}

char *ek_invoke(const char *request) {
	@autoreleasepool {
		NSDictionary *reply;
		@try {
			NSData *data = [NSData dataWithBytes:request length:strlen(request)];
			NSDictionary *req = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
			if (![req isKindOfClass:NSDictionary.class]) fail(@"bad request");
			NSDictionary *args = [req[@"args"] isKindOfClass:NSDictionary.class] ? req[@"args"] : @{};
			reply = @{@"result": run(str(req[@"op"]) ?: @"", args) ?: [NSNull null]};
		} @catch (NSException *ex) {
			reply = @{@"error": [ex.name isEqualToString:@"bridge"] ? ex.reason : @"calendar access failed"};
		}
		NSData *out = [NSJSONSerialization dataWithJSONObject:reply options:0 error:nil];
		if (!out) return strdup("{\"error\":\"calendar access failed\"}");
		char *buf = malloc(out.length + 1);
		memcpy(buf, out.bytes, out.length);
		buf[out.length] = 0;
		return buf;
	}
}
