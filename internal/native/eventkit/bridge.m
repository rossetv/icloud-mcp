#import <CoreLocation/CoreLocation.h>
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

static NSMutableDictionary *ruleDict(EKRecurrenceRule *rule) {
	NSMutableDictionary *r = [@{@"frequency": freqName(rule.frequency), @"interval": @(rule.interval)} mutableCopy];
	if (rule.recurrenceEnd.occurrenceCount > 0) r[@"count"] = @(rule.recurrenceEnd.occurrenceCount);
	if (rule.recurrenceEnd.endDate) r[@"until"] = fmtTime(rule.recurrenceEnd.endDate, NO);
	return r;
}

static NSArray *numbers(id v) { return [v isKindOfClass:NSArray.class] && [v count] ? v : nil; }

// ruleFrom makes a repeat rule. Go has checked which parts fit which frequency.
static EKRecurrenceRule *ruleFrom(NSDictionary *rec) {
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
	NSMutableArray *days = nil;
	for (NSDictionary *d in numbers(rec[@"days"])) {
		if (!days) days = [NSMutableArray new];
		[days addObject:[EKRecurrenceDayOfWeek dayOfWeek:(EKWeekday)[d[@"day"] integerValue] weekNumber:[d[@"week"] integerValue]]];
	}
	return [[EKRecurrenceRule alloc] initRecurrenceWithFrequency:f interval:MAX(1, interval) daysOfTheWeek:days
		daysOfTheMonth:numbers(rec[@"monthDays"]) monthsOfTheYear:numbers(rec[@"months"]) weeksOfTheYear:numbers(rec[@"weeksOfYear"])
		daysOfTheYear:numbers(rec[@"daysOfYear"]) setPositions:numbers(rec[@"setPositions"]) end:end];
}

static NSDictionary *eventDict(EKEvent *e) {
	BOOL ad = e.allDay;
	NSMutableDictionary *d = [@{@"id": e.eventIdentifier ?: @"", @"calendarId": e.calendar.calendarIdentifier ?: @"",
		@"calendarTitle": e.calendar.title ?: @"", @"title": e.title ?: @"",
		@"start": fmtTime(e.startDate, ad), @"end": fmtTime(e.endDate, ad), @"allDay": @(ad),
		@"location": e.location ?: @"", @"notes": e.notes ?: @"", @"url": e.URL.absoluteString ?: @"",
		@"timeZone": e.timeZone.name ?: @"", @"availability": availName(e.availability)} mutableCopy];
	EKRecurrenceRule *rule = e.recurrenceRules.firstObject;
	if (rule) d[@"recurrence"] = ruleDict(rule);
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
		EKRecurrenceRule *rule = ruleFrom(rec);
		for (EKRecurrenceRule *old in [e.recurrenceRules copy]) [e removeRecurrenceRule:old];
		[e addRecurrenceRule:rule];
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

// pageOf puts items in order of time and then id, with those that have no time last, and describes
// the first a.limit of them after the position a.after. next is where the page ends when more follow.
static NSDictionary *pageOf(NSArray *items, NSDictionary *a, NSDate *(^timeOf)(id), NSString *(^idOf)(id), NSDictionary *(^describe)(id)) {
	NSComparator order = ^NSComparisonResult(NSDictionary *x, NSDictionary *y) {
		NSComparisonResult byTime = [x[@"at"] compare:y[@"at"]];
		return byTime != NSOrderedSame ? byTime : [x[@"id"] compare:y[@"id"]];
	};
	NSDictionary *after = [a[@"after"] isKindOfClass:NSDictionary.class] ? a[@"after"] : nil;
	NSMutableArray *rows = [NSMutableArray new];
	for (id item in items) {
		NSDate *t = timeOf(item);
		NSDictionary *row = @{@"at": @(t ? (long long)floor(t.timeIntervalSince1970) : LLONG_MAX), @"id": idOf(item), @"item": item};
		if (!after || order(row, after) == NSOrderedDescending) [rows addObject:row];
	}
	[rows sortWithOptions:NSSortStable usingComparator:order];
	NSUInteger cap = [a[@"limit"] isKindOfClass:NSNumber.class] ? [a[@"limit"] unsignedIntegerValue] : NSUIntegerMax;
	NSMutableArray *out = [NSMutableArray new];
	NSMutableDictionary *page = [@{@"items": out} mutableCopy];
	for (NSDictionary *row in rows) {
		if (out.count >= cap) {
			NSDictionary *last = rows[cap - 1];
			page[@"next"] = @{@"at": last[@"at"], @"id": last[@"id"]};
			break;
		}
		[out addObject:describe(row[@"item"])];
	}
	return page;
}

static NSDictionary *eventPage(NSArray *events, NSDictionary *a) {
	NSString *text = str(a[@"text"]);
	NSMutableArray *hits = [NSMutableArray new];
	for (EKEvent *e in events)
		if (containsText(text, e.title, e.location, e.notes)) [hits addObject:e];
	return pageOf(hits, a, ^(EKEvent *e) { return e.startDate; }, ^(EKEvent *e) { return e.eventIdentifier ?: e.calendarItemIdentifier; },
		^(EKEvent *e) { return eventDict(e); });
}

// draftPages is for the tests: every page of events that are never saved, which needs no access.
static NSArray *draftPages(NSDictionary *a) {
	NSMutableArray *items = [NSMutableArray new], *pages = [NSMutableArray new];
	for (NSDictionary *d in a[@"events"]) {
		EKEvent *e = [EKEvent eventWithEventStore:store()];
		applyEvent(e, d);
		[items addObject:e];
	}
	NSMutableDictionary *query = [a mutableCopy];
	do {
		[pages addObject:eventPage(items, query)];
		query[@"after"] = pages.lastObject[@"next"];
	} while (query[@"after"] && pages.count <= items.count);
	return pages;
}

// The dates of a reminder are clock readings with one time zone for both, or none: a
// floating one, which means that time wherever the owner is.
static BOOL timed(NSDateComponents *c) { return c && c.hour != NSDateComponentUndefined; }

static NSCalendar *gregorian(NSTimeZone *zone) {
	NSCalendar *c = [NSCalendar calendarWithIdentifier:NSCalendarIdentifierGregorian];
	c.timeZone = zone ?: NSTimeZone.localTimeZone;
	return c;
}

static NSDateComponents *clockOf(NSDateComponents *c) {
	NSDateComponents *p = [NSDateComponents new];
	p.year = c.year;
	p.month = c.month;
	p.day = c.day;
	p.hour = timed(c) ? c.hour : 0;
	p.minute = timed(c) && c.minute != NSDateComponentUndefined ? c.minute : 0;
	p.second = timed(c) && c.second != NSDateComponentUndefined ? c.second : 0;
	return p;
}

// instantOf is the moment of a date; one with no zone is read on this Mac's clock.
static NSDate *instantOf(NSDateComponents *c) {
	if (!c || c.year == NSDateComponentUndefined || c.month == NSDateComponentUndefined || c.day == NSDateComponentUndefined) return nil;
	return [gregorian(timed(c) ? c.timeZone : nil) dateFromComponents:clockOf(c)];
}

// parseWhen reads the forms of When in reminders.go; an instant is put on the clock of zone.
static NSDateComponents *parseWhen(NSString *s, NSTimeZone *zone) {
	NSDateComponents *c = [NSDateComponents new];
	int y, mo, d, h, mi, sec;
	if (s.length == 10 && sscanf(s.UTF8String, "%4d-%2d-%2d", &y, &mo, &d) == 3) {
		zone = nil;
	} else if (s.length == 19 && sscanf(s.UTF8String, "%4d-%2d-%2dT%2d:%2d:%2d", &y, &mo, &d, &h, &mi, &sec) == 6) {
		zone = nil;
		c.hour = h;
		c.minute = mi;
		c.second = sec;
	} else {
		NSDate *at = parseTime(s);
		if (!at) return nil;
		c = [gregorian(zone) components:NSCalendarUnitYear | NSCalendarUnitMonth | NSCalendarUnitDay | NSCalendarUnitHour | NSCalendarUnitMinute | NSCalendarUnitSecond fromDate:at];
		c.calendar = gregorian(zone);
		c.timeZone = zone;
		return c;
	}
	c.year = y;
	c.month = mo;
	c.day = d;
	c.calendar = gregorian(nil);
	return c;
}

static NSString *whenText(NSDateComponents *c) {
	if (!instantOf(c)) return @"";
	if (timed(c) && c.timeZone) return fmtTime(instantOf(c), NO);
	NSString *day = [NSString stringWithFormat:@"%04ld-%02ld-%02ld", (long)c.year, (long)c.month, (long)c.day];
	if (!timed(c)) return day;
	NSDateComponents *p = clockOf(c);
	return [day stringByAppendingFormat:@"T%02ld:%02ld:%02ld", (long)p.hour, (long)p.minute, (long)p.second];
}

static BOOL sameZone(NSTimeZone *x, NSTimeZone *y) { return x == y || [x.name isEqualToString:y.name]; }

static BOOL sameWhen(NSDateComponents *x, NSDateComponents *y) {
	if (!x || !y) return x == y;
	return timed(x) == timed(y) && (!timed(x) || sameZone(x.timeZone, y.timeZone)) && [clockOf(x) isEqual:clockOf(y)];
}

// ownStart is a start date someone chose. EventKit fills in the due date as the start, and
// keeps a start that is a day as its midnight; neither says anything.
static NSDateComponents *ownStart(EKReminder *r) {
	NSDateComponents *s = r.startDateComponents, *due = r.dueDateComponents;
	if (!s || !due) return s;
	NSDateComponents *p = clockOf(s);
	BOOL midnight = p.hour == 0 && p.minute == 0 && p.second == 0;
	if (midnight && s.year == due.year && s.month == due.month && s.day == due.day) return nil;
	if (midnight && timed(s) && !timed(due)) {
		s = [s copy];
		s.hour = s.minute = s.second = NSDateComponentUndefined;
	}
	return sameWhen(s, due) ? nil : s;
}

// writeDates sets both dates. EventKit bends a date it is given to the zone and the form of
// the one already there, so what it made of them is read back, and tried again from none.
static void writeDates(EKReminder *r, NSDateComponents *due, NSDateComponents *start, BOOL noStart) {
	for (int again = 0; again < 2; again++) {
		if (again) {
			r.startDateComponents = nil;
			r.dueDateComponents = nil;
		}
		r.startDateComponents = start;
		r.dueDateComponents = due;
		if (noStart) r.startDateComponents = nil;
		if (sameWhen(r.dueDateComponents, due) && (!start || sameWhen(r.startDateComponents, start))) return;
	}
	fail(@"these dates do not go together: give due and start again, in the same form");
}

static BOOL sameForm(NSDateComponents *x, NSDateComponents *y) {
	return timed(x) == timed(y) && (!timed(x) || !x.timeZone == !y.timeZone);
}

static void applyDates(EKReminder *r, NSDictionary *a) {
	NSString *dueText = str(a[@"due"]), *startText = str(a[@"start"]);
	if (!dueText && !startText) return;
	NSTimeZone *zone = str(a[@"timeZone"]) ? [NSTimeZone timeZoneWithName:a[@"timeZone"]] : NSTimeZone.systemTimeZone;
	if (!zone) fail(@"unknown time zone");
	NSDateComponents *due = r.dueDateComponents, *start = ownStart(r);
	// A new time stays on the clock it was on, which may be none, unless a zone is named.
	if (timed(due) && !str(a[@"timeZone"])) zone = due.timeZone;
	if (dueText) {
		due = dueText.length ? parseWhen(dueText, zone) : nil;
		if (dueText.length && !due) fail(@"bad due time");
	}
	if (startText.length) {
		start = parseWhen(startText, timed(due) ? due.timeZone : zone);
		if (!start) fail(@"bad start time");
		if (due && !sameForm(start, due)) fail(@"give start in the same form as the due date");
	} else if (startText) {
		start = nil;
	} else if (start && !due) {
		fail(@"this reminder also has a start date: remove it too with clearStart");
	} else if (timed(start) && due && !timed(due)) {
		fail(@"the start has a time and this due date has none: give start as well, or remove it with clearStart");
	} else if (start && timed(due)) {
		// Both go by one clock; a start that is a day is its midnight.
		start = clockOf(start);
		start.calendar = gregorian(due.timeZone);
		start.timeZone = due.timeZone;
	}
	// A due date with no time lasts all day, so a start in the middle of it is in time.
	if (start && due && [instantOf(start) timeIntervalSinceDate:instantOf(due)] > (timed(due) ? 0 : 86399))
		fail(@"the start is after the due date: give start too, or remove it with clearStart");
	writeDates(r, due, start, startText && !startText.length);
}

static NSDate *dueTime(EKReminder *r) { return timed(r.dueDateComponents) ? instantOf(r.dueDateComponents) : nil; }

static BOOL isPlace(EKAlarm *x) { return x.proximity != EKAlarmProximityNone || x.structuredLocation; }

// The Reminders app keeps the alert of a due time as an alarm set for that moment, so one
// at the due time belongs to it, as one relative to it does.
static BOOL atDue(EKAlarm *x, NSDate *due) { return due && x.absoluteDate && fabs([x.absoluteDate timeIntervalSinceDate:due]) < 1; }

static BOOL tiedToDue(EKAlarm *x, NSDate *due) { return !isPlace(x) && (!x.absoluteDate || atDue(x, due)); }

// ringOnce keeps one alarm for each moment, and of two the one that moves with the due time.
static void ringOnce(EKReminder *r) {
	NSDate *due = dueTime(r);
	NSMutableSet *moments = [NSMutableSet new];
	for (NSNumber *set in @[@NO, @YES]) {
		for (EKAlarm *x in [r.alarms copy]) {
			if (isPlace(x) || x.type == EKAlarmTypeEmail || (x.absoluteDate != nil) != set.boolValue) continue;
			NSDate *at = x.absoluteDate ?: [due dateByAddingTimeInterval:x.relativeOffset];
			if (!at) continue;
			NSNumber *second = @(llround(at.timeIntervalSince1970));
			if ([moments containsObject:second]) [r removeAlarm:x];
			[moments addObject:second];
		}
	}
}

// tellJoined notes each set alarm that now stands at a moment counted from the due time,
// since it moves with that time from here on. One at the due time before did already.
static void tellJoined(EKReminder *r, NSDictionary *a, NSDate *was, NSMutableArray *also) {
	NSDate *due = dueTime(r);
	if (!due) return;
	for (EKAlarm *x in r.alarms) {
		if (isPlace(x) || !x.absoluteDate || x.type == EKAlarmTypeEmail) continue;
		BOOL given = NO;
		if ([a[@"alarmsAt"] isKindOfClass:NSArray.class])
			for (id t in a[@"alarmsAt"]) given |= atDue(x, parseTime(str(t)));
		if (atDue(x, was) && !given) continue;
		if (atDue(x, due)) {
			[also addObject:@"the set alarm at that moment is now the one at the due time and will move with it"];
			continue;
		}
		for (EKAlarm *y in r.alarms) {
			if (isPlace(y) || y.absoluteDate || !atDue(x, [due dateByAddingTimeInterval:y.relativeOffset])) continue;
			[also addObject:[NSString stringWithFormat:@"the set alarm at that moment is now the one %g minutes %@ the due time and will move with it",
				fabs(y.relativeOffset) / 60, y.relativeOffset < 0 ? @"before" : @"after"]];
			break;
		}
	}
}

// applyAlarms changes only the kind of alarm it is given; was is the due time before.
static void applyAlarms(EKReminder *r, NSDictionary *a, NSDate *was, NSMutableArray *also) {
	NSDate *now = dueTime(r);
	NSArray *before = [a[@"alarms"] isKindOfClass:NSArray.class] ? a[@"alarms"] : nil;
	NSArray *at = [a[@"alarmsAt"] isKindOfClass:NSArray.class] ? a[@"alarmsAt"] : nil;
	NSMutableArray<EKAlarm *> *tied = [NSMutableArray new];
	BOOL gone = NO;
	for (EKAlarm *x in r.alarms)
		if (tiedToDue(x, was)) [tied addObject:x];
	if (before) {
		if (before.count && !now) fail(@"alarms count from a due time, and there is none: give due with a time, or use alarmsAt");
		for (EKAlarm *x in tied) [r removeAlarm:x];
		for (NSNumber *m in before) [r addAlarm:[EKAlarm alarmWithRelativeOffset:-60.0 * m.doubleValue]];
	} else if (str(a[@"due"])) {
		if (!now && (was || !r.dueDateComponents)) {
			for (EKAlarm *x in tied) {
				if (!x.absoluteDate && x.relativeOffset != 0)
					fail(@"this reminder has alarms that count from its due time: give alarms as well, or an empty list to remove them");
				[r removeAlarm:x];
				gone = YES;
			}
			if (gone) [also addObject:@"the alarm at the due time was removed with that time"];
		}
		for (EKAlarm *x in tied) {
			if (!now || !x.absoluteDate) continue;
			// A new alarm: the store may keep a changed one beside the old one.
			EKAlarm *moved = [EKAlarm alarmWithRelativeOffset:0];
			if (x.soundName) moved.soundName = x.soundName;
			[r removeAlarm:x];
			[r addAlarm:moved];
		}
		// A due time alone does not ring.
		if (now && !was && !tied.count) [r addAlarm:[EKAlarm alarmWithRelativeOffset:0]];
	}
	if (!at) return;
	for (EKAlarm *x in [r.alarms copy])
		if (!tiedToDue(x, now) && !isPlace(x)) [r removeAlarm:x];
	for (id t in at) {
		NSDate *d = parseTime(str(t));
		if (!d) fail(@"bad alarm time");
		[r addAlarm:[EKAlarm alarmWithAbsoluteDate:d]];
	}
}

static void applyPlace(EKReminder *r, NSDictionary *a) {
	NSDictionary *p = [a[@"place"] isKindOfClass:NSDictionary.class] ? a[@"place"] : nil;
	if (!p && ![a[@"clearPlace"] boolValue]) return;
	for (EKAlarm *x in [r.alarms copy])
		if (isPlace(x)) [r removeAlarm:x];
	if (!p) return;
	EKStructuredLocation *l = [EKStructuredLocation locationWithTitle:str(p[@"title"]) ?: @""];
	l.geoLocation = [[CLLocation alloc] initWithLatitude:[p[@"latitude"] doubleValue] longitude:[p[@"longitude"] doubleValue]];
	l.radius = [p[@"radius"] doubleValue];
	EKAlarm *x = [EKAlarm new];
	x.structuredLocation = l;
	x.proximity = [str(p[@"when"]) isEqualToString:@"leaving"] ? EKAlarmProximityLeave : EKAlarmProximityEnter;
	[r addAlarm:x];
}

static int daysIn(int year, int month) {
	BOOL leap = (year % 4 == 0 && year % 100 != 0) || year % 400 == 0;
	return month == 2 ? 28 + leap : 30 + (month + month / 8) % 2;
}

// has reports whether numbers holds n of total, counted from the start or from the end.
static BOOL has(NSArray<NSNumber *> *numbers, int n, int total) { return [numbers containsObject:@(n)] || [numbers containsObject:@(n - total - 1)]; }

static BOOL anyPast(const int *hits, int count, NSArray *positions, int due) {
	for (int i = 0; i < count; i++)
		if (hits[i] > due && (!positions.count || has(positions, i + 1, count))) return YES;
	return NO;
}

// comesAgain works out whether a repeat falls on a day after the due date. EventKit takes
// one that never does, and the reminder is then gone once it is done. Reminders works out
// dates up to 2050. A day is counted from 1 January of the due year.
static BOOL comesAgain(EKRecurrenceRule *rule, NSDateComponents *due) {
	EKRecurrenceFrequency every = rule.frequency;
	NSArray *days = rule.daysOfTheWeek, *monthDays = rule.daysOfTheMonth, *months = rule.monthsOfTheYear, *yearDays = rule.daysOfTheYear;
	int dueDay = (int)due.day - 1, hits[366], count = 0;
	for (int m = 1; m < due.month; m++) dueDay += daysIn((int)due.year, m);
	NSDateComponents *noon = clockOf(due);
	noon.hour = 12;
	NSCalendar *cal = gregorian(nil);
	int dueWeekday = (int)[cal component:NSCalendarUnitWeekday fromDate:[cal dateFromComponents:noon]] - 1; // 0 is Sunday
	int monday = dueDay - (dueWeekday + 6) % 7, day = 0;
	long period = -1;
	for (int y = (int)due.year; y <= 2050; y++) {
		int inYear = 337 + daysIn(y, 2), yearDay = 0;
		for (int m = 1; m <= 12; m++) {
			int inMonth = daysIn(y, m);
			for (int d = 1; d <= inMonth; d++, day++) {
				yearDay++;
				int weekday = ((dueWeekday + day - dueDay) % 7 + 7) % 7;
				long now = every == EKRecurrenceFrequencyDaily ? day - dueDay
					: every == EKRecurrenceFrequencyWeekly ? (day < monday ? -1 : (day - monday) / 7)
					: every == EKRecurrenceFrequencyMonthly ? (y - due.year) * 12 + m - due.month : y - due.year;
				if (now < 0 || now % rule.interval) continue;
				if (now != period) {
					if (anyPast(hits, count, rule.setPositions, dueDay)) return YES;
					period = now;
					count = 0;
				}
				if (months.count && ![months containsObject:@(m)]) continue;
				if (monthDays.count && !has(monthDays, d, inMonth)) continue;
				if (yearDays.count && !has(yearDays, yearDay, inYear)) continue;
				if (days.count) {
					BOOL on = NO;
					for (EKRecurrenceDayOfWeek *w in days)
						on |= w.dayOfTheWeek == weekday + 1 && (!w.weekNumber || w.weekNumber == (d - 1) / 7 + 1 || w.weekNumber == -((inMonth - d) / 7 + 1));
					if (!on) continue;
				} else if (every == EKRecurrenceFrequencyWeekly ? weekday != dueWeekday
					: every != EKRecurrenceFrequencyDaily && !monthDays.count && !yearDays.count &&
						(d != due.day || (every == EKRecurrenceFrequencyYearly && !months.count && m != due.month))) {
					continue;
				}
				hits[count++] = day;
			}
		}
	}
	return anyPast(hits, count, rule.setPositions, dueDay);
}

// isOver reports whether every repeat of a reminder ended before it is due.
static BOOL isOver(EKReminder *r) {
	NSDate *due = instantOf(r.dueDateComponents);
	for (EKRecurrenceRule *rule in r.recurrenceRules)
		if (!due || !rule.recurrenceEnd.endDate || [rule.recurrenceEnd.endDate compare:due] != NSOrderedAscending) return NO;
	return r.recurrenceRules.count > 0;
}

static void applyRecurrence(EKReminder *r, NSDictionary *a) {
	NSDictionary *rec = [a[@"recurrence"] isKindOfClass:NSDictionary.class] ? a[@"recurrence"] : nil;
	if (rec || [a[@"clearRecurrence"] boolValue]) {
		NSDateComponents *last = str(rec[@"lastDay"]) ? parseWhen(rec[@"lastDay"], nil) : nil;
		if (last) {
			last.day += 1;
			NSDate *over = [gregorian(r.dueDateComponents.timeZone) dateFromComponents:clockOf(last)];
			NSMutableDictionary *full = [rec mutableCopy];
			full[@"until"] = fmtTime([over dateByAddingTimeInterval:-1], NO);
			rec = full;
		}
		EKRecurrenceRule *rule = rec ? ruleFrom(rec) : nil;
		for (EKRecurrenceRule *old in [r.recurrenceRules copy]) [r removeRecurrenceRule:old];
		if (rule) [r addRecurrenceRule:rule];
		NSDate *end = rule.recurrenceEnd.endDate, *due = instantOf(r.dueDateComponents);
		if (end && due && [end compare:due] == NSOrderedAscending) fail(@"the repeat ends before the due date");
	}
	if ((rec || str(a[@"due"])) && r.recurrenceRules.count && !r.dueDateComponents)
		fail(@"a repeating reminder needs a due date: give one, or remove the repeat with clearRecurrence");
	if (rec && !comesAgain(r.recurrenceRules.firstObject, r.dueDateComponents)) fail(@"this repeat never comes again after the due date: change one of them");
}

// applyReminder changes what a holds and nothing else: a reminder may carry more than these
// tools can make. It returns what the change did besides, for the answer.
static NSArray *applyReminder(EKReminder *r, NSDictionary *a) {
	if (str(a[@"title"])) r.title = a[@"title"];
	if (str(a[@"notes"])) r.notes = a[@"notes"];
	if (str(a[@"url"])) r.URL = parseURL(a[@"url"]);
	if (a[@"priority"]) r.priority = [a[@"priority"] unsignedIntegerValue];
	NSDate *was = dueTime(r);
	applyDates(r, a);
	NSMutableArray *also = [NSMutableArray new];
	applyAlarms(r, a, was, also);
	if (a[@"alarms"] || a[@"alarmsAt"] || str(a[@"due"])) {
		tellJoined(r, a, was, also);
		ringOnce(r);
	}
	applyPlace(r, a);
	applyRecurrence(r, a);
	if (str(a[@"due"]) && isOver(r)) [also addObject:@"the due date is past the end of its repeat, so it will not come again"];
	return also;
}

// jsonNumber keeps out numbers JSON has no word for; writing one would raise.
static NSNumber *jsonNumber(double v) { return isfinite(v) ? @(v) : nil; }

static NSDictionary *placeDict(EKAlarm *x) {
	EKStructuredLocation *l = x.structuredLocation;
	NSMutableDictionary *d = [@{@"title": l.title ?: @""} mutableCopy];
	if (x.proximity == EKAlarmProximityEnter) d[@"when"] = @"arriving";
	if (x.proximity == EKAlarmProximityLeave) d[@"when"] = @"leaving";
	if (l.geoLocation) {
		d[@"latitude"] = jsonNumber(l.geoLocation.coordinate.latitude);
		d[@"longitude"] = jsonNumber(l.geoLocation.coordinate.longitude);
	}
	if (l.radius > 0) d[@"radius"] = jsonNumber(l.radius);
	return d;
}

static NSDictionary *reminderRuleDict(EKRecurrenceRule *rule) {
	NSMutableDictionary *d = ruleDict(rule);
	NSMutableArray *days = [NSMutableArray new];
	for (EKRecurrenceDayOfWeek *w in rule.daysOfTheWeek) [days addObject:@{@"day": @(w.dayOfTheWeek), @"week": @(w.weekNumber)}];
	d[@"days"] = days;
	d[@"monthDays"] = rule.daysOfTheMonth;
	d[@"months"] = rule.monthsOfTheYear;
	d[@"weeksOfYear"] = rule.weeksOfTheYear;
	d[@"daysOfYear"] = rule.daysOfTheYear;
	d[@"setPositions"] = rule.setPositions;
	return d;
}

static NSDictionary *reminderNames(EKReminder *r) {
	return @{@"id": r.calendarItemIdentifier ?: @"", @"listId": r.calendar.calendarIdentifier ?: @"",
		@"listTitle": r.calendar.title ?: @"", @"title": r.title ?: @"", @"notes": r.notes ?: @"",
		@"priority": @(r.priority), @"completed": @(r.completed),
		@"completionDate": fmtTime(r.completionDate, NO), @"url": r.URL.absoluteString ?: @"", @"location": r.location ?: @""};
}

static NSDictionary *reminderPlan(EKReminder *r) {
	NSDateComponents *due = r.dueDateComponents, *start = ownStart(r);
	NSDate *dueAt = dueTime(r);
	NSMutableArray *alarms = [NSMutableArray new], *alarmsAt = [NSMutableArray new], *places = [NSMutableArray new], *rules = [NSMutableArray new], *other = [NSMutableArray new];
	for (EKAlarm *x in r.alarms) {
		if (x.type == EKAlarmTypeEmail) [other addObject:@"an alarm that sends an email"];
		else if (x.type == EKAlarmTypeAudio) [other addObject:@"an alarm with a sound of its own"];
		else if (x.type != EKAlarmTypeDisplay) [other addObject:@"an alarm of another kind"];
		if (isPlace(x)) [places addObject:placeDict(x)];
		else if (!tiedToDue(x, dueAt)) [alarmsAt addObject:fmtTime(x.absoluteDate, NO)];
		else if (x.absoluteDate || x.relativeOffset == 0) [alarms addObject:@0]; // -0 would read as "-0"
		else if (jsonNumber(x.relativeOffset)) [alarms addObject:@(-x.relativeOffset / 60)];
	}
	for (EKRecurrenceRule *rule in r.recurrenceRules) [rules addObject:reminderRuleDict(rule)];
	return @{@"due": whenText(due), @"start": whenText(start), @"timeZone": (timed(due) ? due : start).timeZone.name ?: @"",
		@"alarms": alarms, @"alarmsAt": alarmsAt, @"places": places, @"recurrences": rules, @"other": other};
}

// reminderDict never fails: one reminder that cannot be read in full must not hide the others, or a change already saved.
static NSMutableDictionary *reminderDict(EKReminder *r) {
	NSMutableDictionary *d = [reminderNames(r) mutableCopy];
	@try {
		[d addEntriesFromDictionary:reminderPlan(r)];
	} @catch (NSException *ex) {
		d[@"other"] = @[@"dates, alarms or a repeat that cannot be read"];
	}
	return d;
}

static EKReminder *findReminder(NSString *rid) {
	EKCalendarItem *i = rid ? [store() calendarItemWithIdentifier:rid] : nil;
	if (![i isKindOfClass:EKReminder.class]) fail(@"reminder not found");
	return (EKReminder *)i;
}

static EKCalendar *reminderList(NSString *lid) {
	EKCalendar *c = lid ? [store() calendarWithIdentifier:lid] : store().defaultCalendarForNewReminders;
	if (lid && !(c.allowedEntityTypes & EKEntityMaskReminder)) fail(@"unknown calendar");
	checkWritable(c);
	return c;
}

static NSString *reminderFailure(NSError *err, NSString *fallback) {
	if (![err.domain isEqualToString:EKErrorDomain]) return fallback;
	switch (err.code) {
	case EKErrorCalendarReadOnly: return @"calendar is read-only";
	case EKErrorCalendarDoesNotAllowReminders: return @"unknown calendar";
	case EKErrorDatesInverted: return @"the start is after the due date: give start too, or remove it with clearStart";
	case EKErrorRecurringReminderRequiresDueDate: return @"a repeating reminder needs a due date: give one, or remove the repeat with clearRecurrence";
	case EKErrorAlarmGreaterThanRecurrence: return @"an alarm comes earlier than the repeat allows";
	case EKErrorStructuredLocationsNotSupported:
	case EKErrorReminderLocationsNotSupported:
	case EKErrorAlarmProximityNotSupported: return @"the account of this list does not take a place";
	}
	return fallback;
}

static void saveReminder(EKReminder *r) {
	NSError *err = nil;
	if (![store() saveReminder:r commit:YES error:&err]) fail(reminderFailure(err, @"could not save the reminder"));
}

// savedReminder is the reminder as the store kept it, which may be less than it was given.
static NSMutableDictionary *savedReminder(EKReminder *r) {
	NSMutableDictionary *d = reminderDict(r);
	return [r refresh] ? reminderDict(r) : d;
}

// addForeign puts on a reminder what another program could have, and these tools cannot make.
static void addForeign(EKReminder *r) {
	for (NSNumber *f in @[@(EKRecurrenceFrequencyYearly), @(EKRecurrenceFrequencyMonthly)])
		[r addRecurrenceRule:[[EKRecurrenceRule alloc] initRecurrenceWithFrequency:f.integerValue interval:2 end:nil]];
	EKAlarm *email = [EKAlarm alarmWithRelativeOffset:-90], *late = [EKAlarm alarmWithRelativeOffset:600], *place = [EKAlarm new];
	email.emailAddress = @"sam@example.com";
	place.structuredLocation = [EKStructuredLocation locationWithTitle:@"Car"];
	for (EKAlarm *x in @[email, late, place]) [r addAlarm:x];
	r.location = @"Room 4";
}

// draftReminder is for the tests: it makes the changes on a reminder that is never saved,
// which needs no access, and returns what it reads after each.
static NSArray *draftReminder(NSArray *steps) {
	EKReminder *r = [EKReminder reminderWithEventStore:store()];
	NSMutableArray *out = [NSMutableArray new];
	for (NSDictionary *a in steps) {
		if (a[@"foreign"]) addForeign(r);
		NSArray *also = applyReminder(r, a);
		NSMutableDictionary *d = reminderDict(r);
		d[@"also"] = also;
		[out addObject:d];
	}
	return out;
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
		return eventPage([store() eventsMatchingPredicate:p], a);
	}
	if ([op isEqualToString:@"draftPages"]) return draftPages(a);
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
		else {
			// A day more on each side: the store may read a due time with no zone on another clock. The exact range is checked below.
			NSDate *from = parseTime(str(a[@"dueFrom"])), *to = parseTime(str(a[@"dueTo"]));
			p = [store() predicateForIncompleteRemindersWithDueDateStarting:[from dateByAddingTimeInterval:-86400] ending:[to dateByAddingTimeInterval:86400] calendars:lists];
		}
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
				NSDate *d = instantOf(r.dueDateComponents);
				if (!d || (dueFrom && [d compare:dueFrom] == NSOrderedAscending) || (dueTo && [d compare:dueTo] == NSOrderedDescending)) continue;
			}
			if (hits.count >= kMaxReminders) { truncated = YES; break; }
			[hits addObject:r];
		}
		[hits sortWithOptions:NSSortStable usingComparator:^NSComparisonResult(EKReminder *x, EKReminder *y) {
			NSDate *dx = instantOf(x.dueDateComponents), *dy = instantOf(y.dueDateComponents);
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
		r.calendar = reminderList(str(a[@"listId"]));
		NSArray *also = applyReminder(r, a);
		saveReminder(r);
		NSMutableDictionary *d = savedReminder(r);
		d[@"also"] = also;
		return d;
	}
	if ([op isEqualToString:@"updateReminder"]) {
		EKReminder *r = findReminder(str(a[@"id"]));
		NSArray *also = nil;
		@try {
			if (str(a[@"listId"])) r.calendar = reminderList(a[@"listId"]);
			also = applyReminder(r, a);
			if (a[@"completed"]) r.completed = [a[@"completed"] boolValue];
			if (str(a[@"completedAt"])) r.completionDate = parseTime(a[@"completedAt"]);
			saveReminder(r);
		} @catch (NSException *ex) {
			[r rollback];
			@throw;
		}
		NSMutableDictionary *d = savedReminder(r);
		d[@"also"] = also;
		return d;
	}
	if ([op isEqualToString:@"draftReminder"]) return draftReminder(a[@"steps"]);
	if ([op isEqualToString:@"deleteReminder"]) {
		EKReminder *r = findReminder(str(a[@"id"]));
		NSDictionary *d = reminderDict(r);
		NSError *err = nil;
		if (![store() removeReminder:r commit:YES error:&err]) fail(reminderFailure(err, @"could not delete the reminder"));
		return d;
	}
	fail(@"unknown operation");
	return nil;
}

static NSData *jsonOf(NSDictionary *reply) { return [NSJSONSerialization dataWithJSONObject:reply options:0 error:nil]; }

char *ek_invoke(const char *request) {
	@autoreleasepool {
		NSData *out;
		@try {
			NSData *data = [NSData dataWithBytes:request length:strlen(request)];
			NSDictionary *req = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
			if (![req isKindOfClass:NSDictionary.class]) fail(@"bad request");
			NSDictionary *args = [req[@"args"] isKindOfClass:NSDictionary.class] ? req[@"args"] : @{};
			out = jsonOf(@{@"result": run(str(req[@"op"]) ?: @"", args) ?: [NSNull null]});
		} @catch (NSException *ex) {
			out = jsonOf(@{@"error": [ex.name isEqualToString:@"bridge"] ? ex.reason : @"calendar access failed"});
		}
		if (!out) return strdup("{\"error\":\"calendar access failed\"}");
		char *buf = malloc(out.length + 1);
		memcpy(buf, out.bytes, out.length);
		buf[out.length] = 0;
		return buf;
	}
}
