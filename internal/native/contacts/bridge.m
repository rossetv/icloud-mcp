#import <Contacts/Contacts.h>
#import <Foundation/Foundation.h>
#include <stdlib.h>
#include <string.h>
#include "bridge.h"

static CNContactStore *store(void) {
    static CNContactStore *s;
    static dispatch_once_t once;
    dispatch_once(&once, ^{ s = [[CNContactStore alloc] init]; });
    return s;
}

static NSArray *summaryKeys(void) {
    return @[
        [CNContactFormatter descriptorForRequiredKeysForStyle:CNContactFormatterStyleFullName],
        CNContactIdentifierKey, CNContactOrganizationNameKey,
        CNContactEmailAddressesKey, CNContactPhoneNumbersKey,
    ];
}

// The note key is left out on purpose: reading it needs a restricted entitlement.
static NSArray *fullKeys(void) {
    return [summaryKeys() arrayByAddingObjectsFromArray:@[
        CNContactGivenNameKey, CNContactFamilyNameKey, CNContactMiddleNameKey,
        CNContactNicknameKey, CNContactJobTitleKey, CNContactDepartmentNameKey,
        CNContactPostalAddressesKey, CNContactUrlAddressesKey, CNContactBirthdayKey,
    ]];
}

static NSString *str(NSString *s) { return s ?: @""; }

static NSString *displayName(CNContact *c) {
    NSString *n = [CNContactFormatter stringFromContact:c style:CNContactFormatterStyleFullName];
    if (n.length == 0) n = c.organizationName;
    return str(n);
}

static NSString *firstEmail(CNContact *c) {
    return c.emailAddresses.firstObject ? str(c.emailAddresses.firstObject.value) : @"";
}

static NSString *firstPhone(CNContact *c) {
    return c.phoneNumbers.firstObject ? str(c.phoneNumbers.firstObject.value.stringValue) : @"";
}

static NSDictionary *summary(CNContact *c) {
    return @{@"id": c.identifier, @"name": displayName(c), @"organisation": str(c.organizationName),
             @"email": firstEmail(c), @"phone": firstPhone(c)};
}

static NSArray *labeledStrings(NSArray<CNLabeledValue<NSString *> *> *vals) {
    NSMutableArray *out = [NSMutableArray array];
    for (CNLabeledValue<NSString *> *v in vals) [out addObject:@{@"label": str(v.label), @"value": str(v.value)}];
    return out;
}

static NSDictionary *contactJSON(CNContact *c) {
    NSMutableArray *phones = [NSMutableArray array];
    for (CNLabeledValue<CNPhoneNumber *> *v in c.phoneNumbers)
        [phones addObject:@{@"label": str(v.label), @"value": str(v.value.stringValue)}];
    NSMutableArray *addrs = [NSMutableArray array];
    for (CNLabeledValue<CNPostalAddress *> *v in c.postalAddresses) {
        CNPostalAddress *a = v.value;
        [addrs addObject:@{@"label": str(v.label), @"street": str(a.street), @"city": str(a.city),
                           @"state": str(a.state), @"postalCode": str(a.postalCode), @"country": str(a.country)}];
    }
    NSString *bday = @"";
    NSDateComponents *b = c.birthday;
    if (b && b.month != NSDateComponentUndefined && b.day != NSDateComponentUndefined) {
        bday = (b.year != NSDateComponentUndefined && b.year > 0)
            ? [NSString stringWithFormat:@"%04ld-%02ld-%02ld", (long)b.year, (long)b.month, (long)b.day]
            : [NSString stringWithFormat:@"%02ld-%02ld", (long)b.month, (long)b.day];
    }
    return @{@"id": c.identifier, @"name": displayName(c), @"givenName": str(c.givenName),
             @"familyName": str(c.familyName), @"middleName": str(c.middleName), @"nickname": str(c.nickname),
             @"organisation": str(c.organizationName), @"jobTitle": str(c.jobTitle),
             @"department": str(c.departmentName), @"emails": labeledStrings(c.emailAddresses),
             @"phones": phones, @"addresses": addrs, @"urls": labeledStrings(c.urlAddresses), @"birthday": bday};
}

static NSArray<CNLabeledValue *> *toLabeled(NSArray *items, id (^conv)(NSDictionary *)) {
    NSMutableArray *out = [NSMutableArray array];
    for (NSDictionary *d in items) {
        NSString *label = d[@"label"];
        [out addObject:[CNLabeledValue labeledValueWithLabel:label.length ? label : nil value:conv(d)]];
    }
    return out;
}

static BOOL setBirthday(CNMutableContact *c, NSString *s) {
    if (s.length == 0) { c.birthday = nil; return YES; }
    NSArray *p = [s componentsSeparatedByString:@"-"];
    NSDateComponents *dc = [[NSDateComponents alloc] init];
    if (p.count == 3) { dc.year = [p[0] integerValue]; dc.month = [p[1] integerValue]; dc.day = [p[2] integerValue]; }
    else if (p.count == 2) { dc.month = [p[0] integerValue]; dc.day = [p[1] integerValue]; }
    else return NO;
    c.birthday = dc;
    return YES;
}

// Applies every field present in the request; absent fields stay as they are.
static BOOL apply(CNMutableContact *c, NSDictionary *r) {
    NSDictionary *strs = @{@"givenName": @"givenName", @"familyName": @"familyName", @"middleName": @"middleName",
                           @"nickname": @"nickname", @"organisation": @"organizationName",
                           @"jobTitle": @"jobTitle", @"department": @"departmentName"};
    for (NSString *k in strs) if ([r[k] isKindOfClass:[NSString class]]) [c setValue:r[k] forKey:strs[k]];
    if ([r[@"emails"] isKindOfClass:[NSArray class]])
        c.emailAddresses = toLabeled(r[@"emails"], ^id(NSDictionary *d) { return d[@"value"]; });
    if ([r[@"phones"] isKindOfClass:[NSArray class]])
        c.phoneNumbers = toLabeled(r[@"phones"], ^id(NSDictionary *d) { return [CNPhoneNumber phoneNumberWithStringValue:d[@"value"]]; });
    if ([r[@"urls"] isKindOfClass:[NSArray class]])
        c.urlAddresses = toLabeled(r[@"urls"], ^id(NSDictionary *d) { return d[@"value"]; });
    if ([r[@"addresses"] isKindOfClass:[NSArray class]])
        c.postalAddresses = toLabeled(r[@"addresses"], ^id(NSDictionary *d) {
            CNMutablePostalAddress *a = [[CNMutablePostalAddress alloc] init];
            a.street = str(d[@"street"]); a.city = str(d[@"city"]); a.state = str(d[@"state"]);
            a.postalCode = str(d[@"postalCode"]); a.country = str(d[@"country"]);
            return a;
        });
    if ([r[@"birthday"] isKindOfClass:[NSString class]] && !setBirthday(c, r[@"birthday"])) return NO;
    return YES;
}

static NSDictionary *fail(NSString *msg) { return @{@"error": msg}; }

static NSDictionary *failFrom(NSError *e) {
    if (e.code == CNErrorCodeAuthorizationDenied) return @{@"error": @"denied", @"denied": @YES};
    if (e.code == CNErrorCodeRecordDoesNotExist) return fail(@"contact not found");
    return fail(@"contacts request failed");
}

static CNContact *fetch(NSString *ident, NSArray *keys, NSError **err) {
    if (ident.length == 0) return nil;
    return [store() unifiedContactWithIdentifier:ident keysToFetch:keys error:err];
}

static NSDictionary *opSearch(NSDictionary *r) {
    NSString *kind = r[@"kind"], *q = r[@"query"];
    NSPredicate *p = nil;
    if ([kind isEqualToString:@"email"]) p = [CNContact predicateForContactsMatchingEmailAddress:q];
    else if ([kind isEqualToString:@"phone"]) p = [CNContact predicateForContactsMatchingPhoneNumber:[CNPhoneNumber phoneNumberWithStringValue:q]];
    else p = [CNContact predicateForContactsMatchingName:q];
    NSError *err = nil;
    NSArray *found = [store() unifiedContactsMatchingPredicate:p keysToFetch:summaryKeys() error:&err];
    if (!found) return failFrom(err);
    NSInteger limit = [r[@"limit"] integerValue];
    NSMutableArray *out = [NSMutableArray array];
    for (CNContact *c in found) {
        if (limit > 0 && (NSInteger)out.count >= limit) break;
        [out addObject:summary(c)];
    }
    return @{@"contacts": out};
}

// Every contact's name, numbers and addresses, and the country national numbers are written for.
static NSDictionary *opAll(void) {
    CNContactFetchRequest *req = [[CNContactFetchRequest alloc] initWithKeysToFetch:summaryKeys()];
    NSMutableArray *out = [NSMutableArray array];
    NSError *err = nil;
    BOOL ok = [store() enumerateContactsWithFetchRequest:req error:&err usingBlock:^(CNContact *c, BOOL *stop) {
        NSMutableArray *phones = [NSMutableArray array], *emails = [NSMutableArray array];
        for (CNLabeledValue<CNPhoneNumber *> *v in c.phoneNumbers) [phones addObject:str(v.value.stringValue)];
        for (CNLabeledValue<NSString *> *v in c.emailAddresses) [emails addObject:str(v.value)];
        [out addObject:@{@"name": displayName(c), @"phones": phones, @"emails": emails}];
    }];
    if (!ok) return failFrom(err);
    return @{@"region": str([CNContactsUserDefaults sharedDefaults].countryCode), @"people": out};
}

static NSDictionary *opGet(NSDictionary *r) {
    NSError *err = nil;
    CNContact *c = fetch(r[@"id"], fullKeys(), &err);
    return c ? @{@"contact": contactJSON(c)} : failFrom(err);
}

static NSDictionary *opCreate(NSDictionary *r) {
    CNMutableContact *c = [[CNMutableContact alloc] init];
    if (!apply(c, r)) return fail(@"invalid birthday");
    CNSaveRequest *req = [[CNSaveRequest alloc] init];
    [req addContact:c toContainerWithIdentifier:nil];
    NSError *err = nil;
    if (![store() executeSaveRequest:req error:&err]) return failFrom(err);
    CNContact *saved = fetch(c.identifier, fullKeys(), &err);
    return saved ? @{@"contact": contactJSON(saved)} : failFrom(err);
}

static NSDictionary *opUpdate(NSDictionary *r) {
    NSError *err = nil;
    CNContact *c = fetch(r[@"id"], fullKeys(), &err);
    if (!c) return failFrom(err);
    CNMutableContact *m = [c mutableCopy];
    if (!apply(m, r)) return fail(@"invalid birthday");
    CNSaveRequest *req = [[CNSaveRequest alloc] init];
    [req updateContact:m];
    if (![store() executeSaveRequest:req error:&err]) return failFrom(err);
    CNContact *saved = fetch(c.identifier, fullKeys(), &err);
    return saved ? @{@"contact": contactJSON(saved)} : failFrom(err);
}

static NSDictionary *opDelete(NSDictionary *r) {
    NSError *err = nil;
    CNContact *c = fetch(r[@"id"], summaryKeys(), &err);
    if (!c) return failFrom(err);
    NSDictionary *gone = summary(c);
    CNSaveRequest *req = [[CNSaveRequest alloc] init];
    [req deleteContact:[c mutableCopy]];
    if (![store() executeSaveRequest:req error:&err]) return failFrom(err);
    return @{@"contact": gone};
}

int cn_status(void) {
    @autoreleasepool {
        return (int)[CNContactStore authorizationStatusForEntityType:CNEntityTypeContacts];
    }
}

int cn_request(void) {
    @autoreleasepool {
        __block BOOL ok = NO;
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        @try {
            [store() requestAccessForEntityType:CNEntityTypeContacts completionHandler:^(BOOL granted, NSError *e) {
                ok = granted;
                dispatch_semaphore_signal(sem);
            }];
            dispatch_semaphore_wait(sem, DISPATCH_TIME_FOREVER);
        } @catch (NSException *e) {
            return 0;
        }
        return ok ? 1 : 0;
    }
}

char *cn_call(const char *op, const char *req) {
    @autoreleasepool {
        NSDictionary *reply;
        @try {
            NSData *data = [NSData dataWithBytes:req length:strlen(req)];
            NSDictionary *r = [NSJSONSerialization JSONObjectWithData:data options:0 error:nil];
            NSString *name = [NSString stringWithUTF8String:op];
            if (![r isKindOfClass:[NSDictionary class]]) reply = fail(@"bad request");
            else if ([name isEqualToString:@"search"]) reply = opSearch(r);
            else if ([name isEqualToString:@"get"]) reply = opGet(r);
            else if ([name isEqualToString:@"all"]) reply = opAll();
            else if ([name isEqualToString:@"create"]) reply = opCreate(r);
            else if ([name isEqualToString:@"update"]) reply = opUpdate(r);
            else if ([name isEqualToString:@"delete"]) reply = opDelete(r);
            else reply = fail(@"unknown operation");
        } @catch (NSException *e) {
            reply = fail(@"contacts request failed");
        }
        NSData *out = [NSJSONSerialization dataWithJSONObject:reply options:0 error:nil];
        if (!out) return NULL;
        char *buf = malloc(out.length + 1);
        memcpy(buf, out.bytes, out.length);
        buf[out.length] = 0;
        return buf;
    }
}
