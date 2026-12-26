#import <CoreLocation/CoreLocation.h>
#import <EventKit/EventKit.h>
#import <Foundation/Foundation.h>
#import <objc/runtime.h>
#include <copyfile.h>
#include <fcntl.h>
#include <pwd.h>
#include <sys/attr.h>
#include <sys/stat.h>
#include <unistd.h>
#include "bridge.h"

static const NSTimeInterval kFetchTimeout = 30;

// EventKit can add attendees, but its public headers leave these out. Check each with
// respondsToSelector: before calling it, since a macOS update may remove it.
@interface NSObject (EventKitAttendees)
+ (id)attendeeWithName:(NSString *)name emailAddress:(NSString *)email;
- (void)addAttendee:(id)attendee;
- (BOOL)allowsAttendeesModifications;
- (NSString *)emailAddress;
@end

// The same goes for travel time, privacy and attachments, and for these also check the types with takes().
@protocol EventExtras
- (double)travelTime; // seconds
- (void)setTravelTime:(double)seconds;
- (BOOL)allowsTravelTimeModifications;
- (NSInteger)privacyLevel;
- (void)setPrivacyLevel:(NSInteger)level;
- (BOOL)allowsPrivacyLevelModifications;
- (NSArray *)attachments;
- (void)addAttachment:(id)attachment;
- (void)removeAttachment:(id)attachment;
- (BOOL)supportsAddingAttachments;
- (NSSet *)detachedItems;    // the occurrences of a repeat that were changed by hand
- (NSString *)recurrenceSet; // set when a repeat was split, so that a part of it is another event
- (void)setDetachedItems:(NSSet *)items; // these two are for the tests
- (void)setRecurrenceSet:(NSString *)set;
@end

@protocol CalendarExtras
- (NSUInteger)sharingStatus; // 0 is not shared
- (BOOL)isPublished;         // anyone with its address can read it
@end

@protocol AttachmentExtras
- (id)initWithFilepath:(NSURL *)file; // copies the file into a temporary folder of its own; a string raises
- (NSURL *)URLForPendingFileCopy;     // that copy
- (NSString *)UUID;
- (NSString *)fileName;
- (NSString *)contentType;
- (NSNumber *)fileSize;
- (NSURL *)URL; // on the calendar's server
@end

// fits reports whether a method has these types, the first being what it returns.
static BOOL fits(NSMethodSignature *m, const char *types) {
	if (!m || m.numberOfArguments != strlen(types) + 1) return NO;
	for (NSUInteger i = 0; i < strlen(types); i++) {
		char is = i ? [m getArgumentTypeAtIndex:i + 1][0] : m.methodReturnType[0];
		if ((is == 'c' ? 'B' : is) != types[i]) return NO; // a BOOL is a char on Intel
	}
	return YES;
}

static BOOL takes(id o, SEL method, const char *types) {
	return [o respondsToSelector:method] && fits([o methodSignatureForSelector:method], types);
}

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

static NSDictionary *ruleDict(EKRecurrenceRule *rule) {
	NSMutableDictionary *d = [@{@"frequency": freqName(rule.frequency), @"interval": @(rule.interval)} mutableCopy];
	if (rule.recurrenceEnd.occurrenceCount > 0) d[@"count"] = @(rule.recurrenceEnd.occurrenceCount);
	if (rule.recurrenceEnd.endDate) d[@"until"] = fmtTime(rule.recurrenceEnd.endDate, NO);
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

static EKEvent *occurrenceIn(EKEventStore *s, NSString *eid, NSDate *occ) {
	if (!occ) return [s eventWithIdentifier:eid];
	NSDate *from = [occ dateByAddingTimeInterval:-86400], *to = [occ dateByAddingTimeInterval:2 * 86400];
	for (EKEvent *e in [s eventsMatchingPredicate:[s predicateForEventsWithStartDate:from endDate:to calendars:nil]])
		if ([e.eventIdentifier isEqualToString:eid] && fabs([e.startDate timeIntervalSinceDate:occ]) < 1) return e;
	return nil;
}

static EKEvent *findEvent(NSString *eid, NSString *occurrence) {
	if (!eid) fail(@"event id is required");
	EKEvent *found = occurrenceIn(store(), eid, parseTime(occurrence));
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
		NSDictionary *row = @{@"at": @(t ? (long long)floor(t.timeIntervalSince1970) : LLONG_MAX), @"id": idOf(item) ?: @"", @"item": item};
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

// isPlain is false for an alarm that sends an email, opens a file or plays a sound of its own. The type
// does not always tell of a sound.
static BOOL isPlain(EKAlarm *x) { return x.type == EKAlarmTypeDisplay && !x.soundName; }

// ringOnce keeps one alarm for each moment, and of two the one that moves with the item;
// rings is when one of those goes off. An alarm of a kind these tools cannot make is left out of
// it. It reports whether a set alarm went.
static BOOL ringOnce(EKCalendarItem *r, NSDate *(^rings)(EKAlarm *)) {
	NSMutableSet *moments = [NSMutableSet new];
	BOOL went = NO;
	for (NSNumber *set in @[@NO, @YES]) {
		for (EKAlarm *x in [r.alarms copy]) {
			if (isPlace(x) || !isPlain(x) || (x.absoluteDate != nil) != set.boolValue) continue;
			NSDate *at = x.absoluteDate ?: rings(x);
			if (!at) continue;
			NSNumber *second = @(llround(at.timeIntervalSince1970));
			if ([moments containsObject:second]) {
				[r removeAlarm:x];
				went |= set.boolValue;
			}
			[moments addObject:second];
		}
	}
	return went;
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

static EKStructuredLocation *placeFrom(NSDictionary *p) {
	EKStructuredLocation *l = [EKStructuredLocation locationWithTitle:str(p[@"title"]) ?: @""];
	l.geoLocation = [[CLLocation alloc] initWithLatitude:[p[@"latitude"] doubleValue] longitude:[p[@"longitude"] doubleValue]];
	l.radius = [p[@"radius"] doubleValue];
	return l;
}

static void applyPlace(EKReminder *r, NSDictionary *a) {
	NSDictionary *p = [a[@"place"] isKindOfClass:NSDictionary.class] ? a[@"place"] : nil;
	if (!p && ![a[@"clearPlace"] boolValue]) return;
	for (EKAlarm *x in [r.alarms copy])
		if (isPlace(x)) [r removeAlarm:x];
	if (!p) return;
	EKAlarm *x = [EKAlarm new];
	x.structuredLocation = placeFrom(p);
	x.proximity = [str(p[@"when"]) isEqualToString:@"leaving"] ? EKAlarmProximityLeave : EKAlarmProximityEnter;
	[r addAlarm:x];
}

static int daysIn(int year, int month) {
	BOOL leap = (year % 4 == 0 && year % 100 != 0) || year % 400 == 0;
	return month == 2 ? 28 + leap : 30 + (month + month / 8) % 2;
}

// has reports whether numbers holds n of total, counted from the start or from the end.
static BOOL has(NSArray<NSNumber *> *numbers, int n, int total) { return [numbers containsObject:@(n)] || [numbers containsObject:@(n - total - 1)]; }

static BOOL anyHit(const int *hits, int count, NSArray *positions, int due, BOOL again) {
	for (int i = 0; i < count; i++)
		if ((again ? hits[i] > due : hits[i] == due) && (!positions.count || has(positions, i + 1, count))) return YES;
	return NO;
}

// falls works out whether a repeat falls on the day it starts, or again on one after it.
// EventKit takes one that never comes again, and a reminder is then gone once it is done.
// macOS works out dates up to 2050. A day is counted from 1 January of the first year.
static BOOL falls(EKRecurrenceRule *rule, NSDateComponents *due, BOOL again) {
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
					if (anyHit(hits, count, rule.setPositions, dueDay, again)) return YES;
					if (!again && now > 0) return NO;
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
	return anyHit(hits, count, rule.setPositions, dueDay, again);
}

// isOver reports whether every repeat of an item ended before it starts.
static BOOL isOver(EKCalendarItem *i, NSDateComponents *first) {
	NSDate *start = instantOf(first);
	for (EKRecurrenceRule *rule in i.recurrenceRules)
		if (!start || !rule.recurrenceEnd.endDate || [rule.recurrenceEnd.endDate compare:start] != NSOrderedAscending) return NO;
	return i.recurrenceRules.count > 0;
}

// applyRecurrence sets or removes a repeat; first is the day and time it starts from, and what its name.
static void applyRecurrence(EKCalendarItem *i, NSDictionary *a, NSDateComponents *first, NSString *what) {
	NSDictionary *rec = [a[@"recurrence"] isKindOfClass:NSDictionary.class] ? a[@"recurrence"] : nil;
	if (!rec && ![a[@"clearRecurrence"] boolValue]) return;
	NSDateComponents *last = str(rec[@"lastDay"]) ? parseWhen(rec[@"lastDay"], nil) : nil;
	if (last) {
		last.day += 1;
		NSDate *over = [gregorian(first.timeZone) dateFromComponents:clockOf(last)];
		NSMutableDictionary *full = [rec mutableCopy];
		full[@"until"] = fmtTime([over dateByAddingTimeInterval:-1], NO);
		rec = full;
	}
	EKRecurrenceRule *rule = rec ? ruleFrom(rec) : nil;
	for (EKRecurrenceRule *old in [i.recurrenceRules copy]) [i removeRecurrenceRule:old];
	if (!rule) return;
	[i addRecurrenceRule:rule];
	if (!first) return;
	NSDate *end = rule.recurrenceEnd.endDate, *start = instantOf(first);
	if (end && start && [end compare:start] == NSOrderedAscending) fail([@"the repeat ends before " stringByAppendingString:what]);
	if (!falls(i.recurrenceRules.firstObject, first, YES)) fail([NSString stringWithFormat:@"this repeat never comes again after %@: change one of them", what]);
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
		NSDate *due = dueTime(r);
		ringOnce(r, ^(EKAlarm *x) { return [due dateByAddingTimeInterval:x.relativeOffset]; });
	}
	applyPlace(r, a);
	applyRecurrence(r, a, r.dueDateComponents, @"the due date");
	if ((a[@"recurrence"] || str(a[@"due"])) && r.recurrenceRules.count && !r.dueDateComponents)
		fail(@"a repeating reminder needs a due date: give one, or remove the repeat with clearRecurrence");
	if (str(a[@"due"]) && isOver(r, r.dueDateComponents)) [also addObject:@"the due date is past the end of its repeat, so it will not come again"];
	return also;
}

// jsonNumber keeps out numbers JSON has no word for; writing one would raise.
static NSNumber *jsonNumber(double v) { return isfinite(v) ? @(v) : nil; }

static NSMutableDictionary *placeDict(EKStructuredLocation *l) {
	NSMutableDictionary *d = [@{@"title": l.title ?: @""} mutableCopy];
	if (l.geoLocation) {
		d[@"latitude"] = jsonNumber(l.geoLocation.coordinate.latitude);
		d[@"longitude"] = jsonNumber(l.geoLocation.coordinate.longitude);
	}
	if (l.radius > 0) d[@"radius"] = jsonNumber(l.radius);
	return d;
}

static NSDictionary *alarmPlace(EKAlarm *x) {
	NSMutableDictionary *d = placeDict(x.structuredLocation);
	if (x.proximity == EKAlarmProximityEnter) d[@"when"] = @"arriving";
	if (x.proximity == EKAlarmProximityLeave) d[@"when"] = @"leaving";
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
		if (isPlace(x)) [places addObject:alarmPlace(x)];
		else if (!tiedToDue(x, dueAt)) [alarmsAt addObject:fmtTime(x.absoluteDate, NO)];
		else if (x.absoluteDate || x.relativeOffset == 0) [alarms addObject:@0]; // -0 would read as "-0"
		else if (jsonNumber(x.relativeOffset)) [alarms addObject:@(-x.relativeOffset / 60)];
	}
	for (EKRecurrenceRule *rule in r.recurrenceRules) [rules addObject:ruleDict(rule)];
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

// eventExtra reads one undocumented value; what cannot be read is left out, and never hides the event.
static NSNumber *eventExtra(NSNumber *(^read)(void)) {
	@try {
		return read();
	} @catch (NSException *ex) {
		return nil;
	}
}

static double travelSeconds(EKEvent *e) {
	NSNumber *n = eventExtra(^NSNumber * { return takes(e, @selector(travelTime), "d") ? jsonNumber([(id<EventExtras>)e travelTime]) : nil; });
	return MAX(0, n.doubleValue);
}

static NSString *privacyName(EKEvent *e) {
	NSNumber *n = eventExtra(^NSNumber * { return takes(e, @selector(privacyLevel), "q") ? @([(id<EventExtras>)e privacyLevel]) : nil; });
	NSArray *names = @[@"", @"personal", @"private", @"confidential"];
	NSInteger level = n.integerValue;
	return level >= 0 && level < (NSInteger)names.count ? names[(NSUInteger)level] : @"";
}

static NSArray *attachmentsOf(EKEvent *e) {
	if (!takes(e, @selector(attachments), "@")) return @[];
	id all = [(id<EventExtras>)e attachments];
	return [all isKindOfClass:NSArray.class] ? all : @[];
}

static NSDictionary *attachmentDict(id<AttachmentExtras, NSObject> x) {
	NSMutableDictionary *d = [NSMutableDictionary new];
	if (takes(x, @selector(UUID), "@")) d[@"id"] = str([x UUID]);
	d[@"name"] = takes(x, @selector(fileName), "@") ? str([x fileName]) : nil;
	if (takes(x, @selector(contentType), "@")) d[@"type"] = str([x contentType]);
	NSNumber *size = takes(x, @selector(fileSize), "@") ? [x fileSize] : nil;
	if ([size isKindOfClass:NSNumber.class]) d[@"size"] = @(size.longLongValue);
	NSURL *url = takes(x, @selector(URL), "@") ? [x URL] : nil;
	if ([url isKindOfClass:NSURL.class]) d[@"uploaded"] = [url.scheme.lowercaseString hasPrefix:@"http"] && url.host.length && ![url.host isEqualToString:@"localhost"] ? @YES : @NO;
	return d;
}

// ringTime is when an alarm that counts from the start goes off, as macOS works it out in
// CalculateAlarmFireDate: whole days go by this Mac's calendar, and 09:00 on the day of an all-day
// event, or on one before it, by the clock on the wall. The travel time comes off last.
static NSDate *ringTime(EKEvent *e, EKAlarm *x) {
	NSInteger offset = (NSInteger)x.relativeOffset, size = labs(offset), sign = offset < 0 ? -1 : 1;
	NSDate *at = [e.startDate dateByAddingTimeInterval:offset];
	if (offset <= -15 * 3600 || offset >= 9 * 3600) {
		NSCalendar *cal = gregorian(nil);
		NSDateComponents *c = [NSDateComponents new];
		c.day = sign * (size / 86400);
		c.second = sign * (size % 86400);
		at = [cal dateByAddingComponents:c toDate:e.startDate options:0];
		if (size % 86400 == (offset < 0 ? 15 : 9) * 3600) {
			c = [cal components:NSCalendarUnitYear | NSCalendarUnitMonth | NSCalendarUnitDay | NSCalendarUnitMinute | NSCalendarUnitSecond fromDate:at];
			c.hour = 9;
			at = [cal dateFromComponents:c];
		}
	}
	return [at dateByAddingTimeInterval:-travelSeconds(e)];
}

static NSArray *ringTimes(EKEvent *e) {
	NSMutableSet *at = [NSMutableSet new];
	for (EKAlarm *x in e.alarms)
		if (!isPlace(x)) [at addObject:fmtTime(x.absoluteDate ?: ringTime(e, x), NO)];
	return [at.allObjects sortedArrayUsingSelector:@selector(compare:)];
}

// firstOf is the start as a clock reading, for working out repeats.
static NSDateComponents *firstOf(EKEvent *e) {
	NSTimeZone *zone = e.allDay ? nil : e.timeZone;
	NSDateComponents *c = [gregorian(zone) components:NSCalendarUnitYear | NSCalendarUnitMonth | NSCalendarUnitDay | NSCalendarUnitHour | NSCalendarUnitMinute | NSCalendarUnitSecond fromDate:e.startDate];
	c.timeZone = zone;
	return c;
}

// Series is what a change can reach: an event alone, or all that the store lists of its repeat.
@interface Series : NSObject
@property(nonatomic) BOOL repeats;
@property(nonatomic) NSDate *first;             // when a repeat begins; nil when that is not known
@property(nonatomic) NSArray<EKEvent *> *found; // in order of start
@property(nonatomic) BOOL sure;                 // no occurrence changed by hand is missing, so no guest is
@property(nonatomic) BOOL ends;                 // the last one found is the last there is
@end

@implementation Series
- (NSUInteger)guests {
	NSMutableSet *who = [NSMutableSet new];
	for (EKEvent *e in self.found)
		for (EKParticipant *p in e.attendees)
			if (!p.isCurrentUser) [who addObject:(partEmail(p).length ? partEmail(p) : p.name ?: @"").lowercaseString];
	return who.count;
}
@end

static BOOL repeats(EKEvent *e) { return e.hasRecurrenceRules || e.isDetached; }

static NSArray *byStart(NSArray *events) {
	return [events sortedArrayUsingDescriptors:@[[NSSortDescriptor sortDescriptorWithKey:@"startDate" ascending:YES]]];
}

static NSString *seriesID(EKEvent *e) { return [e.calendarItemExternalIdentifier componentsSeparatedByString:@"/RID="].firstObject; }

static const NSTimeInterval kYear = 366 * 86400;

// changedByHand adds what EventKit itself holds as changed by hand to found, and reports whether that could be read.
static BOOL changedByHand(EKEvent *e, NSMutableSet *found) {
	if (!takes(e, @selector(detachedItems), "@") || !takes(e, @selector(recurrenceSet), "@")) return NO;
	@try {
		for (id x in [(id<EventExtras>)e detachedItems])
			if ([x isKindOfClass:EKEvent.class]) [found addObject:x];
		return ![(id<EventExtras>)e recurrenceSet];
	} @catch (NSException *ex) {
		return NO;
	}
}

// masterOf picks the event that holds the whole repeat. An occurrence changed by hand can have an id of
// its own, and is not that.
static EKEvent *masterOf(EKEvent *e, NSArray *candidates) {
	EKEvent *master = nil;
	for (EKEvent *x in candidates)
		if ([x isKindOfClass:EKEvent.class] && x.hasRecurrenceRules && !x.isDetached && (!master || [x.startDate compare:master.startDate] == NSOrderedAscending)) master = x;
	return master ?: (e.isDetached ? nil : e);
}

// lastDay is when a repeat ends, nil when it does not or only counts.
static NSDate *lastDay(EKEvent *master) {
	return master.recurrenceRules.count == 1 ? master.recurrenceRules.firstObject.recurrenceEnd.endDate : nil;
}

// seriesFrom puts together what the store listed and what EventKit holds as changed by hand, wherever
// that is now: it is to those that EventKit copies a file. A repeat that was split goes on in another event.
static Series *seriesFrom(EKEvent *e, NSDictionary *a, EKEvent *master, NSArray *listed, BOOL whole) {
	Series *s = [Series new];
	s.found = @[e];
	s.sure = YES;
	s.repeats = repeats(e);
	if (!s.repeats) return s;
	s.first = master.startDate;
	if (spanOf(a) != EKSpanFutureEvents) return s;
	NSMutableSet *found = [NSMutableSet setWithArray:listed];
	[found addObject:e];
	s.sure = master && changedByHand(master, found);
	s.ends = s.sure && whole && lastDay(master);
	s.found = byStart(found.allObjects);
	return s;
}

// listed looks through the calendar of e for its repeat. EventKit looks through at most four years at a time.
static NSArray *listed(EKEvent *e, NSDate *from, NSDate *to, BOOL *whole) {
	NSMutableArray *found = [NSMutableArray new];
	*whole = YES;
	for (int part = 0; [from compare:to] == NSOrderedAscending; part++) {
		if (part == 25) {
			*whole = NO;
			break;
		}
		NSDate *next = [from dateByAddingTimeInterval:3 * kYear];
		NSPredicate *p = [store() predicateForEventsWithStartDate:from endDate:[next earlierDate:to] calendars:e.calendar ? @[e.calendar] : nil];
		for (EKEvent *x in [store() eventsMatchingPredicate:p])
			if ([x.eventIdentifier isEqualToString:e.eventIdentifier] || (seriesID(e) && [seriesID(x) isEqualToString:seriesID(e)])) [found addObject:x];
		from = next;
	}
	return found;
}

// seriesOf lists a repeat from a year before it begins to a year after its end or, when it has no last
// day, to four years from now.
static Series *seriesOf(EKEvent *e, NSDictionary *a) {
	if (!repeats(e)) return seriesFrom(e, a, nil, nil, YES);
	NSMutableArray *candidates = [NSMutableArray new];
	EKEvent *own = [store() eventWithIdentifier:e.eventIdentifier];
	if (own) [candidates addObject:own];
	if (!masterOf(e, candidates) || e.isDetached)
		for (EKCalendarItem *x in seriesID(e) ? [store() calendarItemsWithExternalIdentifier:seriesID(e)] : nil)
			if ([x.calendar.calendarIdentifier isEqualToString:e.calendar.calendarIdentifier]) [candidates addObject:x];
	EKEvent *master = masterOf(e, candidates);
	if (spanOf(a) != EKSpanFutureEvents) return seriesFrom(e, a, master, nil, YES);
	NSDate *end = lastDay(master);
	BOOL whole = NO;
	NSArray *all = listed(e, [master.startDate ?: e.startDate dateByAddingTimeInterval:-kYear],
		end ? [end dateByAddingTimeInterval:kYear] : [[e.startDate laterDate:NSDate.date] dateByAddingTimeInterval:4 * kYear], &whole);
	return seriesFrom(e, a, master, all, whole);
}

static NSString *statusName(EKEventStatus s) {
	switch (s) {
	case EKEventStatusConfirmed: return @"confirmed";
	case EKEventStatusTentative: return @"tentative";
	case EKEventStatusCanceled: return @"cancelled";
	default: return @"";
	}
}

static NSDictionary *eventNames(EKEvent *e) {
	BOOL ad = e.allDay;
	NSMutableDictionary *d = [@{@"id": e.eventIdentifier ?: @"", @"calendarId": e.calendar.calendarIdentifier ?: @"",
		@"calendarTitle": e.calendar.title ?: @"", @"title": e.title ?: @"",
		@"start": fmtTime(e.startDate, ad), @"end": fmtTime(e.endDate, ad), @"allDay": @(ad), @"floating": !ad && !e.timeZone ? @YES : @NO,
		@"location": e.location ?: @"", @"notes": e.notes ?: @"", @"url": e.URL.absoluteString ?: @"",
		@"timeZone": e.timeZone.name ?: @"", @"availability": availName(e.availability)} mutableCopy];
	NSMutableArray *att = [NSMutableArray new];
	for (EKParticipant *p in e.attendees) [att addObject:partDict(p)];
	d[@"attendees"] = att;
	if (e.organizer) d[@"organiser"] = partDict(e.organizer);
	return d;
}

static NSDictionary *eventPlan(EKEvent *e) {
	NSMutableArray *alarms = [NSMutableArray new], *alarmsAt = [NSMutableArray new], *rules = [NSMutableArray new], *other = [NSMutableArray new];
	for (EKAlarm *x in e.alarms) {
		if (isPlace(x)) {
			[other addObject:@"an alarm at a place"];
			continue;
		}
		if (x.type == EKAlarmTypeEmail) [other addObject:@"an alarm that sends an email"];
		else if (x.type == EKAlarmTypeProcedure) [other addObject:@"an alarm that opens a file"];
		if (x.absoluteDate) [alarmsAt addObject:fmtTime(x.absoluteDate, NO)];
		else if (x.relativeOffset == 0) [alarms addObject:@0]; // -0 would read as "-0"
		else if (jsonNumber(x.relativeOffset)) [alarms addObject:@(-x.relativeOffset / 60)];
	}
	for (EKRecurrenceRule *rule in e.recurrenceRules) [rules addObject:ruleDict(rule)];
	return @{@"alarms": alarms, @"alarmsAt": alarmsAt, @"recurrences": rules, @"other": other, @"changedAlone": @(e.isDetached),
		@"status": e.status == EKEventStatusCanceled ? statusName(e.status) : @"",
		@"travelTime": @(travelSeconds(e) / 60), @"privacy": privacyName(e)};
}

static NSDictionary *eventRest(EKEvent *e) {
	NSMutableDictionary *d = [@{@"rings": ringTimes(e), @"status": statusName(e.status), @"created": fmtTime(e.creationDate, NO), @"modified": fmtTime(e.lastModifiedDate, NO)} mutableCopy];
	if (e.isDetached && e.occurrenceDate && ![e.occurrenceDate isEqualToDate:e.startDate]) d[@"originalStart"] = fmtTime(e.occurrenceDate, NO);
	if (e.structuredLocation.geoLocation) d[@"place"] = placeDict(e.structuredLocation);
	return d;
}

static NSArray *attachmentDicts(EKEvent *e) {
	NSMutableArray *out = [NSMutableArray new];
	@try {
		for (id x in attachmentsOf(e)) [out addObject:attachmentDict(x)];
	} @catch (NSException *ex) {
		[out addObject:@{@"name": @"an attachment that cannot be read"}];
	}
	return out;
}

// eventDict describes an event, in a list without what only one that is read needs. It never fails, as reminderDict.
static NSMutableDictionary *eventDict(EKEvent *e, BOOL whole) {
	NSMutableDictionary *d = [eventNames(e) mutableCopy];
	d[@"attachments"] = attachmentDicts(e);
	@try {
		[d addEntriesFromDictionary:eventPlan(e)];
		if (whole) [d addEntriesFromDictionary:eventRest(e)];
	} @catch (NSException *ex) {
		d[@"other"] = @[@"alarms, a repeat or a place that cannot be read"];
	}
	return d;
}

static NSDictionary *eventPage(NSArray *events, NSDictionary *a) {
	NSString *text = str(a[@"text"]);
	NSMutableArray *hits = [NSMutableArray new];
	for (EKEvent *e in events)
		if (containsText(text, e.title, e.location, e.notes)) [hits addObject:e];
	return pageOf(hits, a, ^(EKEvent *e) { return e.startDate; }, ^(EKEvent *e) { return e.eventIdentifier ?: e.calendarItemIdentifier; },
		^(EKEvent *e) { return (NSDictionary *)eventDict(e, NO); });
}

// eventTime reads a start or end; one with no zone is on the clock the event goes by.
static NSDate *eventTime(NSString *s, EKEvent *e) {
	if (s.length == 10 && !e.allDay) fail(@"a start or end with no time goes with allDay");
	if (s.length != 19 || e.allDay) return parseTime(s.length == 19 ? [s substringToIndex:10] : s);
	NSDateComponents *c = parseWhen(s, nil);
	c.timeZone = e.timeZone;
	return instantOf(c);
}

// videoCall is the part of the notes in which macOS keeps the link of a video call.
static NSString *videoCall(NSString *notes) {
	if (!notes) return nil;
	NSRange r = [notes rangeOfString:@"-{3,}\\( [^\\n]* \\)-{3,}\\n(?s:.*?)---===---" options:NSRegularExpressionSearch];
	return r.location == NSNotFound ? nil : [notes substringWithRange:r];
}

static void applyNotes(EKEvent *e, NSDictionary *a, NSMutableArray *also) {
	NSString *notes = str(a[@"notes"]), *call = videoCall(e.notes);
	if (!notes) return;
	if (call && ![notes containsString:call]) {
		if (videoCall(notes)) fail(@"the notes hold a video call, and these would change it: leave that part out to keep it as it is; it is changed in the Calendar app");
		notes = notes.length ? [NSString stringWithFormat:@"%@\n\n%@", notes, call] : call;
		[also addObject:@"macOS keeps the link of the video call in the notes, so that part stayed; it is removed in the Calendar app"];
	}
	e.notes = notes;
}

// setAllDay keeps the alarms as they are: EventKit puts its own in place of those that count from the start.
static void setAllDay(EKEvent *e, NSDictionary *a, NSMutableArray *also) {
	BOOL on = [a[@"allDay"] boolValue];
	if (e.allDay == on) return;
	NSMutableArray<EKAlarm *> *counted = [NSMutableArray new];
	for (EKAlarm *x in e.alarms)
		if (!x.absoluteDate && !isPlace(x)) [counted addObject:[x copy]];
	e.allDay = on;
	for (EKAlarm *x in [e.alarms copy])
		if (!x.absoluteDate && !isPlace(x)) [e removeAlarm:x];
	for (EKAlarm *x in counted) [e addAlarm:x];
	if (counted.count && !a[@"alarms"])
		[also addObject:on ? @"its alarms now count from midnight as the day starts: see rings, and give alarms if that is not wanted" : @"its alarms now count from the start time instead of midnight: see rings, and give alarms if that is not wanted"];
}

static void applyTimes(EKEvent *e, NSDictionary *a, NSMutableArray *also) {
	if (!e.allDay && !e.timeZone && MAX(str(a[@"start"]).length, str(a[@"end"]).length) > 19)
		[also addObject:@"the event has no time zone, so it stays at that time on the clock wherever the owner is; to make it one moment for everyone give timeZone as well"];
	if (str(a[@"start"])) {
		NSDate *d = eventTime(a[@"start"], e);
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
		NSDate *d = eventTime(a[@"end"], e);
		if (!d) fail(@"bad end time");
		e.endDate = e.allDay && [a[@"end"] length] <= 19 ? endOfDay(d) : d;
	}
}

static void applyAvailability(EKEvent *e, NSDictionary *a) {
	NSString *name = str(a[@"availability"]);
	if (!name) return;
	for (EKEventAvailability v = EKEventAvailabilityBusy; v <= EKEventAvailabilityUnavailable; v++)
		if ([availName(v) isEqualToString:name]) e.availability = v;
	if (![availName(e.availability) isEqualToString:name]) fail(@"this calendar does not take that availability; most take busy and free");
}

static void applyTravel(EKEvent *e, NSDictionary *a, NSMutableArray *also) {
	NSNumber *minutes = a[@"travelTime"];
	if (!minutes || minutes.doubleValue * 60 == travelSeconds(e)) return;
	NSString *missing = @"this version of macOS does not let the program set a travel time; it is set in the Calendar app";
	if (!takes(e, @selector(travelTime), "d") || !takes(e, @selector(setTravelTime:), "vd") || !takes(e, @selector(allowsTravelTimeModifications), "B")) fail(missing);
	if (minutes.doubleValue > 0 && e.allDay) fail(@"a travel time needs an event with a start time, and this one lasts all day");
	@try {
		if (![(id<EventExtras>)e allowsTravelTimeModifications])
			fail(@"this calendar does not take a travel time. To ring before leaving, give alarms that count from the start: the journey and the time before leaving, added up");
		[(id<EventExtras>)e setTravelTime:minutes.doubleValue * 60];
	} @catch (NSException *ex) {
		if ([ex.name isEqualToString:@"bridge"]) @throw;
		fail(missing);
	}
	if (a[@"alarms"]) return;
	for (EKAlarm *x in e.alarms) {
		if (x.absoluteDate || isPlace(x)) continue;
		[also addObject:@"the alarms already there count from the time to leave, so they moved with the travel time: see rings"];
		return;
	}
}

static void applyPrivacy(EKEvent *e, NSDictionary *a) {
	NSString *name = str(a[@"privacy"]);
	if (!name || [name isEqualToString:privacyName(e).length ? privacyName(e) : @"normal"]) return;
	NSString *missing = @"this version of macOS does not let the program set the privacy; it is set in the Calendar app";
	if (!takes(e, @selector(privacyLevel), "q") || !takes(e, @selector(setPrivacyLevel:), "vq") || !takes(e, @selector(allowsPrivacyLevelModifications), "B")) fail(missing);
	@try {
		if (![(id<EventExtras>)e allowsPrivacyLevelModifications]) fail(@"this calendar does not take a private event");
		[(id<EventExtras>)e setPrivacyLevel:[name isEqualToString:@"private"] ? 2 : 0];
	} @catch (NSException *ex) {
		if ([ex.name isEqualToString:@"bridge"]) @throw;
		fail(missing);
	}
}

static NSString *spoken(NSDate *d, EKEvent *e) {
	NSDateFormatter *f = [NSDateFormatter new];
	f.locale = [NSLocale localeWithLocaleIdentifier:@"en_US_POSIX"];
	f.timeZone = e.allDay || !e.timeZone ? NSTimeZone.localTimeZone : e.timeZone;
	f.dateFormat = e.allDay ? @"yyyy-MM-dd" : @"yyyy-MM-dd HH:mm";
	return [f stringFromDate:d];
}

// written is a date as a call takes it, on the clock of the event; "-" is none.
static NSString *written(NSDate *d, EKEvent *e) {
	if (!d) return @"-";
	if (e.allDay) return spoken(d, e);
	NSISO8601DateFormatter *f = [NSISO8601DateFormatter new];
	f.timeZone = e.timeZone ?: NSTimeZone.localTimeZone;
	return [f stringFromDate:d];
}

// applyEventAlarms changes only the kind of alarm it is given.
static void applyEventAlarms(EKEvent *e, NSDictionary *a, NSMutableArray *also) {
	NSArray *before = [a[@"alarms"] isKindOfClass:NSArray.class] ? a[@"alarms"] : nil;
	NSArray *at = [a[@"alarmsAt"] isKindOfClass:NSArray.class] ? a[@"alarmsAt"] : nil;
	BOOL stayed = NO;
	for (EKAlarm *x in [e.alarms copy]) {
		if (isPlace(x) || !(x.absoluteDate ? at : before)) continue;
		if (x.type == EKAlarmTypeEmail || x.type == EKAlarmTypeProcedure) {
			stayed = YES;
			continue;
		}
		if (!isPlain(x)) [also addObject:x.absoluteDate ? [NSString stringWithFormat:@"an alarm with a sound of its own went: at %@", spoken(x.absoluteDate, e)]
			: [NSString stringWithFormat:@"an alarm with a sound of its own went: %g minutes before", x.relativeOffset ? -x.relativeOffset / 60 : 0]];
		[e removeAlarm:x];
	}
	if (stayed) [also addObject:@"an alarm that sends an email or opens a file stayed, since it could not be put back; it is removed in the Calendar app"];
	for (NSNumber *m in before) [e addAlarm:[EKAlarm alarmWithRelativeOffset:-60.0 * m.doubleValue]];
	for (id t in at) {
		NSDate *d = parseTime(str(t));
		if (!d) fail(@"bad alarm time");
		[e addAlarm:[EKAlarm alarmWithAbsoluteDate:d]];
	}
	if ((before || at || str(a[@"start"]) || a[@"travelTime"]) && ringOnce(e, ^(EKAlarm *x) { return ringTime(e, x); }))
		[also addObject:@"a set alarm fell on the same moment as one that counts from the start, so only that one is left, and it moves with the event"];
}

// applyEvent changes what a holds and nothing else, as applyReminder.
static NSMutableArray *applyEvent(EKEvent *e, NSDictionary *a) {
	NSMutableArray *also = [NSMutableArray new];
	if (a[@"allDay"]) setAllDay(e, a, also);
	if (str(a[@"title"])) e.title = a[@"title"];
	if (str(a[@"location"])) e.location = [a[@"location"] length] ? a[@"location"] : nil;
	if ([a[@"place"] isKindOfClass:NSDictionary.class]) e.structuredLocation = placeFrom(a[@"place"]);
	applyNotes(e, a, also);
	if (str(a[@"url"])) e.URL = parseURL(a[@"url"]);
	if (str(a[@"timeZone"])) {
		NSTimeZone *tz = [a[@"timeZone"] length] ? [NSTimeZone timeZoneWithName:a[@"timeZone"]] : nil;
		if ([a[@"timeZone"] length] && !tz) fail(@"unknown time zone");
		e.timeZone = tz;
	}
	applyTimes(e, a, also);
	applyAvailability(e, a);
	applyTravel(e, a, also);
	applyEventAlarms(e, a, also);
	BOOL repeated = e.hasRecurrenceRules;
	applyRecurrence(e, a, firstOf(e), @"the start");
	if (repeated && a[@"recurrence"]) [also addObject:@"occurrences changed by hand are gone where the new repeat does not fall on their day"];
	if (str(a[@"start"]) && isOver(e, firstOf(e))) [also addObject:@"the start is past the end of its repeat, so it will not come again"];
	applyPrivacy(e, a);
	return also;
}

static NSString *const kNoAttachments = @"this version of macOS does not let the program change attachments; they are changed in the Calendar app";

static void needAttachments(EKEvent *e, SEL change) {
	if (!takes(e, @selector(attachments), "@") || !takes(e, @selector(supportsAddingAttachments), "B") || !takes(e, change, "v@")) fail(kNoAttachments);
	if (e.organizer && !e.organizer.isCurrentUser) fail(@"someone else organises this event, so only they can change its attachments");
	if (![(id<EventExtras>)e supportsAddingAttachments]) fail(@"this calendar does not take attachments");
}

// The data-protection classes of a file. The first two cannot be opened while the Mac is locked.
enum { kProtected = 1, kProtectedUnlessOpen = 2, kProtectedUntilFirstUnlock = 3 };

static BOOL closedWhileLocked(int class) { return class == kProtected || class == kProtectedUnlessOpen; }

// unprotect replaces macOS's own copy of an attached file by one that can be read at any time, and returns 0 or an errno.
// macOS keeps that copy "protected unless open", so while the Mac is locked nothing can open it again, and the calendar's
// sync sends a file only once, right after the save. always is for the tests: it replaces an unprotected copy too.
static int unprotect(NSString *root, NSString *uuid, NSString *from, BOOL always) {
	if (!uuid.length) return ENOENT;
	NSFileManager *files = NSFileManager.defaultManager;
	NSError *err = nil;
	NSArray *folders = [files contentsOfDirectoryAtPath:root error:&err];
	if (!folders) return (int)[err.userInfo[NSUnderlyingErrorKey] code] ?: ENOENT;
	NSString *dir = nil, *name = nil;
	for (NSString *folder in folders) {
		dir = [[root stringByAppendingPathComponent:folder] stringByAppendingPathComponent:uuid];
		NSArray *held = [files contentsOfDirectoryAtPath:dir error:nil];
		if (held.count > 1) return ENOENT;
		if ((name = held.firstObject)) break;
	}
	struct stat is, given;
	const char *copy = [dir stringByAppendingPathComponent:name ?: @""].UTF8String;
	if (!name || lstat(copy, &is) || !S_ISREG(is.st_mode)) return ENOENT;
	if (stat(from.UTF8String, &given)) return errno;
	if (given.st_size != is.st_size) return EINVAL;

	struct attrlist want = {.bitmapcount = ATTR_BIT_MAP_COUNT, .commonattr = ATTR_CMN_DATA_PROTECT_FLAGS};
	struct { uint32_t length, flags; } got = {0};
	if (getattrlist(copy, &want, &got, sizeof got, FSOPT_NOFOLLOW)) return errno;
	if (!always && !closedWhileLocked(got.flags & 0x1f)) return 0;

	const char *fresh = [dir stringByAppendingPathComponent:NSUUID.UUID.UUIDString].UTF8String;
	int in = open(from.UTF8String, O_RDONLY | O_CLOEXEC);
	if (in < 0) return errno;
	int out = open(fresh, O_CREAT | O_EXCL | O_WRONLY | O_CLOEXEC, 0600), failed = out < 0 ? errno : 0;
	if (!failed) {
		fcntl(out, F_SETPROTECTIONCLASS, kProtectedUntilFirstUnlock);
		if (closedWhileLocked(fcntl(out, F_GETPROTECTIONCLASS))) failed = EPERM;
		else if (fcopyfile(in, out, NULL, COPYFILE_DATA)) failed = errno;
		if (close(out) && !failed) failed = errno;
		if (!failed && rename(fresh, copy)) failed = errno;
		if (failed) unlink(fresh);
	}
	close(in);
	return failed;
}

// unprotectAll does so for the files that addFiles attached, and lists those it failed for. It never raises: they are attached already.
static NSArray *unprotectAll(NSArray *made) {
	struct passwd *me = getpwuid(getuid()); // NSHomeDirectory() is the sandbox's own folder
	NSString *root = [(me ? @(me->pw_dir) : @"") stringByAppendingPathComponent:@"Library/Group Containers/group.com.apple.calendar/Attachments"];
	NSMutableArray *out = [NSMutableArray new];
	for (NSDictionary *x in made) {
		int failed = EIO;
		@try {
			failed = unprotect(root, x[@"uuid"], x[@"path"], NO);
		} @catch (NSException *ex) {
			failed = EIO;
		}
		if (failed) [out addObject:@{@"name": [x[@"path"] lastPathComponent], @"error": @(failed)}];
	}
	return out;
}

// addFiles attaches files by path, and puts the id, the path and the path of macOS's own copy of each in made. The limits are iCloud's own: https://support.apple.com/103188
static void addFiles(EKEvent *e, NSArray *paths, NSMutableArray *made) {
	needAttachments(e, @selector(addAttachment:));
	Class cls = NSClassFromString(@"EKAttachment");
	if (!fits([cls instanceMethodSignatureForSelector:@selector(initWithFilepath:)], "@@") || !fits([cls instanceMethodSignatureForSelector:@selector(URLForPendingFileCopy)], "@")) fail(kNoAttachments);
	unsigned long long size = 0;
	NSArray *had = attachmentsOf(e);
	for (id x in had) size += [attachmentDict(x)[@"size"] unsignedLongLongValue];
	for (NSString *path in paths) size += [[NSFileManager.defaultManager attributesOfItemAtPath:path error:nil] fileSize];
	if (had.count + paths.count > 20) fail(@"an event holds at most 20 attachments");
	if (size > 20000000) fail(@"the attachments of an event may take 20 MB in all");
	for (NSString *path in paths) {
		id<AttachmentExtras> x = [(id<AttachmentExtras>)[cls alloc] initWithFilepath:[NSURL fileURLWithPath:path isDirectory:NO]];
		NSURL *copy = [x URLForPendingFileCopy]; // asked before the save
		if (!copy) fail(@"macOS could not read the file, so nothing was attached");
		[(id<EventExtras>)e addAttachment:x];
		[made addObject:@{@"uuid": (takes(x, @selector(UUID), "@") ? str([x UUID]) : nil) ?: @"", @"path": path, @"copy": copy.path ?: @""}];
	}
}

static NSArray *fileNames(EKEvent *e) {
	NSMutableArray *out = [NSMutableArray new];
	for (NSDictionary *x in attachmentDicts(e)) [out addObject:x[@"name"] ?: @""];
	return out;
}

static void removeFile(EKEvent *e, NSString *aid) {
	needAttachments(e, @selector(removeAttachment:));
	for (id x in attachmentsOf(e)) {
		if (![attachmentDict(x)[@"id"] isEqualToString:aid]) continue;
		[(id<EventExtras>)e removeAttachment:x];
		return;
	}
	fail(@"the event has no such attachment; read it again");
}

// changeFiles adds or removes attachments, and turns what an undocumented part raises into plain words.
static void changeFiles(EKEvent *e, NSDictionary *a, NSMutableArray *made) {
	@try {
		if (a[@"files"]) addFiles(e, a[@"files"], made);
		else removeFile(e, str(a[@"attachmentId"]));
	} @catch (NSException *ex) {
		if ([ex.name isEqualToString:@"bridge"]) @throw;
		fail(kNoAttachments);
	}
}

static BOOL isAt(NSDate *x, NSDate *y) { return x && y && fabs([x timeIntervalSinceDate:y]) < 1; }

// wholeOnly refuses a change that a repeating event holds once for all its occurrences, unless it reaches them all.
static void wholeOnly(EKEvent *e, Series *s, NSDictionary *a) {
	if (!s.repeats) return;
	BOOL later = spanOf(a) == EKSpanFutureEvents;
	NSDate *from = parseTime(str(a[@"occurrence"])) ?: (e.isDetached ? e.startDate : s.first);
	if ((a[@"recurrence"] || a[@"clearRecurrence"]) && !later) fail(@"a repeat is changed from an occurrence on, not for one alone: give span all");
	if ((a[@"calendarId"] || a[@"privacy"] || a[@"files"] || a[@"attachmentId"]) && !(later && !e.isDetached && isAt(s.first, from)))
		fail(@"a repeating event has one calendar, one privacy and one set of attachments for every occurrence, past ones too: give span all, the id of the repeat and not of an occurrence changed by hand, and as occurrence the first one or none");
}

// cutsRepeat reports whether a change makes occurrences go or move, so that it matters from which one on.
static BOOL cutsRepeat(NSDictionary *a) {
	for (NSString *key in @[@"start", @"end", @"allDay", @"timeZone", @"recurrence", @"clearRecurrence", @"delete"])
		if (a[key]) return YES;
	return NO;
}

static EKEvent *occurrenceBefore(EKEvent *e, Series *s) {
	EKEvent *before = nil;
	for (EKEvent *x in s.found)
		if ([x.startDate timeIntervalSinceDate:e.startDate] < -1) before = x;
	return before;
}

static NSDate *nextToCome(NSArray<EKEvent *> *found) {
	for (EKEvent *x in byStart(found))
		if (x.startDate.timeIntervalSinceNow > 0) return x.startDate;
	return nil;
}

// takesPast reports whether a change from occ on takes all of a repeat along that is over. A read without
// an occurrence gives the first one, so its start alone does not show that this is meant.
static BOOL takesPast(EKEvent *e, Series *s, NSDictionary *a, NSDate *occ) {
	if (!a[@"delete"] && !a[@"clearRecurrence"] && !a[@"recurrence"] && !a[@"start"]) return NO;
	BOOL first = isAt(s.first, occ) || !occurrenceBefore(e, s); // the original first one may be gone
	return first && [occ compare:[gregorian(nil) startOfDayForDate:NSDate.date]] == NSOrderedAscending;
}

// needFrom refuses to cut a repeat when the call does not say where, since EventKit would begin at the
// first occurrence ever, or when it takes the past along and does not say so.
static void needFrom(EKEvent *e, Series *s, NSDictionary *a) {
	if (!s.repeats || spanOf(a) != EKSpanFutureEvents || !cutsRepeat(a)) return;
	NSDate *occ = parseTime(str(a[@"occurrence"]));
	if (occ && ([a[@"wholeHistory"] boolValue] || !takesPast(e, s, a, occ))) return;
	fail([NSString stringWithFormat:@"%@ %@ %@", occ ? @"history" : @"since", written(s.first, e), written(nextToCome(s.found), e)]);
}

// tellFirst says of a repeat that was read without an occurrence that this is the first one, and which is next.
static void tellFirst(EKEvent *e, NSDictionary *a, NSArray *found, NSMutableArray *also) {
	if (!e.hasRecurrenceRules || e.isDetached || parseTime(str(a[@"occurrence"]))) return;
	NSDate *next = nextToCome(found);
	[also addObject:[NSString stringWithFormat:@"this is the first occurrence of a repeat, not the next one; %@", next
		? [NSString stringWithFormat:@"the next one is occurrence %@", written(next, e)] : @"none is known that is still to come"]];
}

// reachOf says what a change that cuts a repeat leaves as it was and what goes. Call it before the change, which moves e.
static NSString *reachOf(EKEvent *e, NSDictionary *a, Series *s) {
	if (!s.repeats || spanOf(a) != EKSpanFutureEvents || !cutsRepeat(a)) return nil;
	EKEvent *before = occurrenceBefore(e, s), *next = nil;
	for (EKEvent *x in s.found)
		if (!next && [x.startDate timeIntervalSinceDate:e.startDate] > 1) next = x;
	NSString *at = spoken(e.startDate, e), *last = s.ends ? [@" to " stringByAppendingString:spoken(s.found.lastObject.startDate, e)] : @"";
	NSString *stay = before ? [NSString stringWithFormat:@"the occurrences before it, the last on %@, stay as they were", spoken(before.startDate, e)] : s.first ? @"there were none before it" : @"it is not known what was before it";
	NSString *later = next ? [NSString stringWithFormat:@"later ones, from %@ on%@, are gone", spoken(next.startDate, e), last] : @"there were no later ones";
	if (a[@"delete"]) return [NSString stringWithFormat:@"the occurrence on %@ is gone; %@; %@", at, later, stay];
	if (a[@"clearRecurrence"]) return [NSString stringWithFormat:@"the occurrence on %@ stays, now alone; %@; %@", at, later, stay];
	if (a[@"recurrence"]) return [NSString stringWithFormat:@"from %@ on the new repeat is followed in place of the old one; %@", at, stay];
	return [NSString stringWithFormat:@"the occurrence on %@ and later ones were changed, and moved if their time was; %@", at, stay];
}

static BOOL sameTitle(NSString *x, NSString *y) { return [x ?: @"" isEqualToString:y ?: @""]; }

// checkBefore makes sure that what was to stay of a repeat did.
static void checkBefore(EKEvent *before, NSMutableArray *also) {
	if (!before) return;
	@try {
		NSDate *from = [before.startDate dateByAddingTimeInterval:-1], *to = [before.startDate dateByAddingTimeInterval:1];
		EKEventStore *fresh = [EKEventStore new];
		for (EKEvent *x in [fresh eventsMatchingPredicate:[fresh predicateForEventsWithStartDate:from endDate:to calendars:nil]])
			if (fabs([x.startDate timeIntervalSinceDate:before.startDate]) < 1 && sameTitle(x.title, before.title)) return;
	} @catch (NSException *ex) {
	}
	[also addObject:[NSString stringWithFormat:@"BUT the occurrence before it, on %@, was not found again: tell the owner, and look at the calendar", spoken(before.startDate, before)]];
}

// sharingOf is nil when EventKit does not say.
static NSNumber *sharingOf(EKCalendar *c) {
	return eventExtra(^NSNumber * {
		if (!takes(c, @selector(sharingStatus), "Q") || !takes(c, @selector(isPublished), "B")) return nil;
		return [(id<CalendarExtras>)c isPublished] ? @1 : @([(id<CalendarExtras>)c sharingStatus]);
	});
}

// tellSharing says who else can see a file that was attached.
static void tellSharing(NSDictionary *a, NSNumber *sharing, NSMutableArray *also) {
	if (!a[@"files"] || (sharing && sharing.integerValue == 0)) return;
	[also addObject:sharing ? @"the calendar is shared, so the people it is shared with can see the files" : @"it is not known whether its calendar is shared; if it is, the people it is shared with can see the files"];
}

// needGuests refuses to put a file before guests nobody was told about: the call has to say how many there are.
// EventKit copies a file on a repeat to every occurrence that was changed by hand, so their guests count too.
static void needGuests(Series *s, NSDictionary *a) {
	if (a[@"files"] && (s.guests != [a[@"guests"] unsignedIntegerValue] || !s.sure != [a[@"unsure"] boolValue]))
		fail([NSString stringWithFormat:@"guests %lu%@", (unsigned long)s.guests, s.sure ? @"" : @" unsure"]);
}

static NSString *encodedURL(NSDictionary *a) { return parseURL(str(a[@"url"])).absoluteString ?: @""; }

// filesAnswer adds to the answer of a change of files what was on the event before and the copies macOS made.
static NSMutableDictionary *filesAnswer(NSMutableDictionary *d, NSArray *had, NSArray *made) {
	d[@"had"] = had;
	d[@"copies"] = [made valueForKey:@"copy"];
	return d;
}

// savedEvent reads an event back from the store, so that the answer says what was kept and not what was asked.
static NSMutableDictionary *savedEvent(EKEvent *e, NSDictionary *a, NSMutableArray *also) {
	EKEvent *kept = nil;
	@try {
		kept = occurrenceIn([EKEventStore new], e.eventIdentifier, e.startDate);
	} @catch (NSException *ex) {
		kept = nil;
	}
	if (!kept) [also addObject:@"it was saved, but could not be read back, so it is not known what was kept: read it again"];
	NSMutableDictionary *d = eventDict(kept ?: e, YES);
	d[@"encodedURL"] = encodedURL(a);
	d[@"unread"] = kept ? @NO : @YES;
	d[@"also"] = also;
	return d;
}

// tellRest adds what can only be said of an event once it is saved: EventKit moves a repeat along with its start.
static void tellRest(NSDictionary *a, EKEvent *e, NSMutableArray *also) {
	EKRecurrenceRule *rule = e.recurrenceRules.firstObject;
	if (rule && (a[@"recurrence"] || a[@"start"]) && !falls(rule, firstOf(e), NO))
		[also addObject:@"the start is not on a day its repeat falls on, so it comes on that day once besides"];
}

// tellGuests says when others learn of a change. What is only the owner's own, such as an alarm, does not count.
static void tellGuests(NSDictionary *a, EKEvent *e, Series *s, NSMutableArray *also) {
	NSMutableSet *changed = [NSMutableSet setWithArray:a.allKeys];
	[changed minusSet:[NSSet setWithArray:@[@"id", @"occurrence", @"span", @"alarms", @"alarmsAt", @"availability", @"travelTime", @"privacy", @"wholeHistory"]]];
	if ((!s.guests && s.sure) || !changed.count) return;
	if (e.organizer && !e.organizer.isCurrentUser) [also addObject:@"someone else organises this event, so the change may stay in this calendar only"];
	else if (!s.guests) [also addObject:@"occurrences changed by hand can have guests of their own, and not all of those could be looked at: the calendar's server may send such guests an update"];
	else [also addObject:[NSString stringWithFormat:@"the calendar's server may send its guests an update: %lu%@", (unsigned long)s.guests,
		s.sure ? @"" : @", and perhaps more on occurrences changed by hand that could not be looked at"]];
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
	for (int i = 0; i < 2; i++) // alike, since EventKit gives them in no order
		[r addRecurrenceRule:[[EKRecurrenceRule alloc] initRecurrenceWithFrequency:EKRecurrenceFrequencyYearly interval:2 end:nil]];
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

static NSDictionary *reminderPage(NSArray *reminders, NSDictionary *a) {
	NSString *text = str(a[@"text"]);
	NSDate *dueFrom = parseTime(str(a[@"dueFrom"])), *dueTo = parseTime(str(a[@"dueTo"]));
	NSMutableArray *hits = [NSMutableArray new];
	for (EKReminder *r in reminders) {
		if (!containsText(text, r.title, r.notes, nil)) continue;
		if (dueFrom || dueTo) {
			NSDate *d = instantOf(r.dueDateComponents);
			if (!d || (dueFrom && [d compare:dueFrom] == NSOrderedAscending) || (dueTo && [d compare:dueTo] == NSOrderedDescending)) continue;
		}
		[hits addObject:r];
	}
	return pageOf(hits, a, ^(EKReminder *r) { return instantOf(r.dueDateComponents); }, ^(EKReminder *r) { return r.calendarItemIdentifier; },
		^(EKReminder *r) { return (NSDictionary *)reminderDict(r); });
}

// DraftEvent is for the tests: an event whose calendar takes everything when full is set, as
// iCloud's should, and whose EventKit lacks the undocumented parts when old is.
@interface DraftEvent : EKEvent
@property(nonatomic) BOOL full, old, byHand;
@property(nonatomic) EKEventAvailability kept;
@end

@implementation DraftEvent
- (BOOL)isDetached { return self.byHand; }
- (BOOL)allowsTravelTimeModifications { return self.full; }
- (BOOL)allowsPrivacyLevelModifications { return self.full; }
- (BOOL)supportsAddingAttachments { return self.full; }
- (EKEventAvailability)availability { return self.full ? self.kept : EKEventAvailabilityNotSupported; }
- (void)setAvailability:(EKEventAvailability)v { self.kept = v; }
- (BOOL)respondsToSelector:(SEL)s {
	return !(self.old && protocol_getMethodDescription(@protocol(EventExtras), s, YES, YES).name) && [super respondsToSelector:s];
}
@end

// addForeignToEvent puts on an event what the Calendar app or another program could have, and these tools cannot make.
static void addForeignToEvent(EKEvent *e) {
	[e addRecurrenceRule:[[EKRecurrenceRule alloc] initRecurrenceWithFrequency:EKRecurrenceFrequencyDaily interval:1 end:nil]];
	EKAlarm *email = [EKAlarm alarmWithRelativeOffset:-90], *loud = [EKAlarm alarmWithRelativeOffset:-1200], *place = [EKAlarm new];
	email.emailAddress = @"sam@example.com";
	loud.soundName = @"Basso";
	place.structuredLocation = [EKStructuredLocation locationWithTitle:@"Car"];
	place.proximity = EKAlarmProximityLeave;
	for (EKAlarm *x in @[email, loud, place]) [e addAlarm:x];
}

static void addGuest(EKEvent *e, NSString *email) {
	[e addAttendee:[NSClassFromString(@"EKAttendee") attendeeWithName:@"Sam Example" emailAddress:email]];
}

// draftSeries is seriesOf, with the other occurrences that a test names in place of the store.
static Series *draftSeries(DraftEvent *e, NSDictionary *a) {
	NSMutableArray *others = [NSMutableArray new], *byHand = [NSMutableArray new], *masters = [NSMutableArray arrayWithObject:e];
	for (NSDictionary *o in numbers(a[@"others"])) {
		EKEvent *x = [EKEvent eventWithEventStore:store()];
		x.startDate = parseTime(o[@"start"]);
		if (str(o[@"guest"])) addGuest(x, o[@"guest"]);
		[o[@"hand"] boolValue] ? [byHand addObject:x] : [others addObject:x];
	}
	if (byHand.count && ![(id<EventExtras>)e detachedItems].count) [(id<EventExtras>)e setDetachedItems:[NSSet setWithArray:byHand]];
	if ([a[@"split"] boolValue]) [(id<EventExtras>)e setRecurrenceSet:@"another part"];
	if (str(a[@"master"]).length) {
		EKEvent *x = [EKEvent eventWithEventStore:store()];
		x.startDate = parseTime(a[@"master"]);
		[x addRecurrenceRule:[[EKRecurrenceRule alloc] initRecurrenceWithFrequency:EKRecurrenceFrequencyWeekly interval:1 end:nil]];
		[masters addObject:x];
	}
	if (a[@"read"]) return seriesFrom(e, @{@"span": @"future"}, e, others, YES);
	return seriesFrom(e, a, masterOf(e, masters), others, YES);
}

static NSArray *draftSteps(NSDictionary *a) {
	DraftEvent *e = (DraftEvent *)[DraftEvent eventWithEventStore:store()];
	e.full = [a[@"full"] boolValue];
	NSMutableArray *out = [NSMutableArray new];
	for (NSDictionary *full in a[@"steps"]) {
		NSMutableDictionary *step = [full mutableCopy]; // without what is only for the test
		[step removeObjectsForKeys:@[@"old", @"guest", @"foreign", @"others", @"split", @"sharing", @"byHand", @"master"]];
		e.old = [full[@"old"] boolValue];
		e.byHand = [full[@"byHand"] boolValue];
		if (full[@"guest"]) addGuest(e, @"sam@example.com");
		Series *series = draftSeries(e, full);
		if (step[@"id"] && !step[@"read"]) {
			needOccurrence(e, step);
			wholeOnly(e, series, step);
			needFrom(e, series, step);
			needGuests(series, step);
		}
		NSString *reach = step[@"id"] ? reachOf(e, step, series) : nil;
		NSMutableArray *also = [NSMutableArray new];
		NSArray *had = fileNames(e);
		NSMutableArray *made = [NSMutableArray new];
		if (step[@"files"] || step[@"attachmentId"]) changeFiles(e, step, made);
		else also = applyEvent(e, step);
		if (full[@"foreign"]) addForeignToEvent(e);
		if (step[@"read"]) tellFirst(e, step, series.found, also);
		if (reach) [also addObject:reach];
		tellRest(step, e, also);
		tellGuests(step, e, series, also);
		tellSharing(step, [full[@"sharing"] isKindOfClass:NSNumber.class] ? full[@"sharing"] : nil, also);
		NSMutableDictionary *d = eventDict(e, YES);
		d[@"encodedURL"] = encodedURL(step);
		d[@"also"] = also;
		[out addObject:filesAnswer(d, had, made)];
	}
	return out;
}

static void setMacZone(const char *name) {
	if (name) setenv("TZ", name, 1);
	else unsetenv("TZ");
	[NSTimeZone resetSystemTimeZone];
}

// draftEvent is for the tests, as draftReminder; zone puts this Mac in another time zone for it.
static NSArray *draftEvent(NSDictionary *a) {
	if (!str(a[@"zone"]).length) return draftSteps(a);
	const char *tz = getenv("TZ");
	NSString *was = tz ? @(tz) : nil;
	setMacZone(str(a[@"zone"]).UTF8String);
	@try {
		return draftSteps(a);
	} @finally {
		setMacZone(was.UTF8String);
	}
}

// draftPages is for the tests: every page of events or reminders that are never saved, which needs no access.
static NSArray *draftPages(NSDictionary *a) {
	NSMutableArray *items = [NSMutableArray new], *pages = [NSMutableArray new];
	for (NSDictionary *d in a[@"events"]) {
		EKEvent *e = [EKEvent eventWithEventStore:store()];
		applyEvent(e, d);
		[items addObject:e];
	}
	for (NSDictionary *d in a[@"reminders"]) {
		EKReminder *r = [EKReminder reminderWithEventStore:store()];
		applyReminder(r, d);
		[items addObject:r];
	}
	NSMutableDictionary *query = [a mutableCopy];
	do {
		[pages addObject:a[@"events"] ? eventPage(items, query) : reminderPage(items, query)];
		query[@"after"] = pages.lastObject[@"next"];
	} while (query[@"after"] && pages.count <= items.count);
	return pages;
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
	if ([op isEqualToString:@"event"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		NSMutableArray *also = [NSMutableArray new];
		BOOL whole = NO, first = e.hasRecurrenceRules && !parseTime(str(a[@"occurrence"]));
		tellFirst(e, a, first ? listed(e, NSDate.date, [NSDate.date dateByAddingTimeInterval:4 * kYear], &whole) : nil, also);
		NSMutableDictionary *d = eventDict(e, YES);
		d[@"also"] = also;
		return d;
	}
	if ([op isEqualToString:@"createEvent"]) {
		EKEvent *e = [EKEvent eventWithEventStore:store()];
		EKCalendar *c = str(a[@"calendarId"]) ? [store() calendarWithIdentifier:a[@"calendarId"]] : store().defaultCalendarForNewEvents;
		if (!c && str(a[@"calendarId"])) fail(@"unknown calendar");
		checkWritable(c);
		e.calendar = c;
		NSMutableArray *also = applyEvent(e, a);
		save(e, EKSpanThisEvent);
		tellRest(a, e, also);
		return savedEvent(e, a, also);
	}
	if ([op isEqualToString:@"updateEvent"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		Series *series = seriesOf(e, a);
		wholeOnly(e, series, a);
		needFrom(e, series, a);
		NSString *reach = reachOf(e, a, series);
		EKEvent *before = reach ? occurrenceBefore(e, series) : nil;
		__block NSMutableArray *also = nil;
		changeAndSave(e, spanOf(a), ^{
			if (str(a[@"calendarId"])) {
				EKCalendar *c = [store() calendarWithIdentifier:a[@"calendarId"]];
				if (!c) fail(@"unknown calendar");
				checkWritable(c);
				e.calendar = c;
			}
			also = applyEvent(e, a);
		});
		if (reach) [also addObject:reach];
		checkBefore(before, also);
		tellRest(a, e, also);
		tellGuests(a, e, series, also);
		return savedEvent(e, a, also);
	}
	if ([op isEqualToString:@"attachments"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		Series *series = seriesOf(e, a);
		wholeOnly(e, series, a);
		needGuests(series, a);
		NSArray *had = fileNames(e);
		NSMutableArray *hadIds = [NSMutableArray new], *made = [NSMutableArray new];
		for (NSDictionary *x in attachmentDicts(e))
			if (x[@"id"]) [hadIds addObject:x[@"id"]];
		BOOL synced = e.calendar.source.sourceType != EKSourceTypeLocal;
		changeAndSave(e, spanOf(a), ^{ changeFiles(e, a, made); });
		NSArray *stillProtected = synced ? unprotectAll(made) : nil; // before all else: the sync comes for the files within a second
		NSMutableArray *also = [NSMutableArray new];
		tellGuests(a, e, series, also);
		tellSharing(a, sharingOf(e.calendar), also);
		NSMutableDictionary *d = savedEvent(e, a, also);
		d[@"hadIds"] = hadIds;
		d[@"synced"] = @(synced);
		d[@"protected"] = stillProtected;
		return filesAnswer(d, had, made);
	}
	if ([op isEqualToString:@"uploads"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		EKEvent *fresh = occurrenceIn([EKEventStore new], e.eventIdentifier, e.startDate); // the shared store may lag behind the sync
		if (!fresh) fail(@"event not found");
		return @{@"attachments": attachmentDicts(fresh)};
	}
	if ([op isEqualToString:@"addAttendees"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		__block NSUInteger added = 0;
		changeAndSave(e, spanOf(a), ^{ added = addAttendees(e, [a[@"attendees"] isKindOfClass:NSArray.class] ? a[@"attendees"] : @[]); });
		return @{@"event": eventDict(e, YES), @"added": @(added)};
	}
	if ([op isEqualToString:@"deleteEvent"]) {
		EKEvent *e = findEvent(str(a[@"id"]), str(a[@"occurrence"]));
		checkWritable(e.calendar);
		needOccurrence(e, a);
		NSMutableDictionary *cut = [a mutableCopy], *d = eventDict(e, YES);
		cut[@"delete"] = @YES;
		Series *series = seriesOf(e, a);
		needFrom(e, series, cut);
		NSString *reach = reachOf(e, cut, series);
		EKEvent *before = reach ? occurrenceBefore(e, series) : nil;
		NSError *err = nil;
		if (![store() removeEvent:e span:spanOf(a) commit:YES error:&err]) fail(saveFailure(err, @"could not delete the event"));
		NSMutableArray *also = [NSMutableArray new];
		if (reach) [also addObject:reach];
		checkBefore(before, also);
		d[@"also"] = also;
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
		// Apple does not say what a nil list means, so it must not read as "no reminders".
		if (!found) fail(@"macOS gave no list of reminders at all: either none match, or it could not read them; try again to be sure");
		return reminderPage(found, a);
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
	if ([op isEqualToString:@"draftTitles"]) return sameTitle(str(a[@"title"]), str(a[@"other"])) ? @YES : @NO;
	if ([op isEqualToString:@"draftSharing"]) return sharingOf([EKCalendar calendarForEntityType:EKEntityTypeEvent eventStore:store()]);
	if ([op isEqualToString:@"draftEvent"]) return draftEvent(a);
	if ([op isEqualToString:@"draftReminder"]) return draftReminder(a[@"steps"]);
	if ([op isEqualToString:@"unprotect"]) return @{@"error": @(unprotect(str(a[@"root"]), str(a[@"uuid"]), str(a[@"from"]), [a[@"always"] boolValue]))}; // for the tests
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
